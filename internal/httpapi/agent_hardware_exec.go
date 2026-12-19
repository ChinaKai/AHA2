package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
)

const (
	hardwareWaitPollInterval    = 50 * time.Millisecond
	hardwareWaitBufferBytes     = 256 << 10
	hardwareWaitOutputBytes     = 24 << 10
	hardwareSendMaxWait         = 15 * time.Second
	hardwareSendExpectWait      = 5 * time.Second
	hardwareExpectMaxBytes      = 256
	hardwareExecMaxCommandBytes = 4096
	hardwareExecDefaultTimeout  = 30
	hardwareExecMaxTimeout      = 120
	hardwareExecCaptureBytes    = 1 << 20
)

// hardwareOutputWait is the received text in one wait window: ANSI stripped,
// credential redacted by the history boundary, bounded to its tail.
type hardwareOutputWait struct {
	text      string
	truncated bool
	nextAfter int64
	matched   bool
	timedOut  bool
}

// hardwareWaitOutput polls retained terminal rows after the cursor until
// match reports true, the window ends or ctx ends. Without match it waits the
// whole window. The text passes the same redaction as hardware_terminal_read
// (applied to the whole window, see below), and the cursor never moves
// backwards. timedOut is set only when a match was requested and missed.
func (s *Server) hardwareWaitOutput(ctx context.Context, group domain.HardwareGroup, transport string, after int64, wait time.Duration, match func(string) bool) hardwareOutputWait {
	result := hardwareOutputWait{nextAfter: after}
	deadline := time.Now().Add(wait)
	// Raw received rows of the whole window stay in memory (bounded) and are
	// redacted, decoded and ANSI-stripped together on every poll. Joining
	// separately redacted polls would mask a credential-prefix tail at each
	// poll boundary for good (an exit status "1" before "27_" when the
	// credential starts with "1") and split a UTF-8 rune into U+FFFD.
	var raw []domain.HardwareIOEvent
	rawBytes := 0
	text := ""
	for {
		grew := false
		for {
			page, err := s.store.HardwareIOPage(ctx, group.TaskID, group.ID, transport, result.nextAfter, 500)
			if err != nil || len(page.Items) == 0 {
				break
			}
			advanced := false
			for _, item := range page.Items {
				if item.Sequence <= result.nextAfter {
					continue
				}
				result.nextAfter = item.Sequence
				advanced = true
				if item.Direction == "rx" {
					raw = append(raw, item)
					rawBytes += len(item.Data)
					grew = true
				}
			}
			for rawBytes > hardwareWaitBufferBytes && len(raw) > 1 {
				rawBytes -= len(raw[0].Data)
				raw = raw[1:]
				result.truncated = true
			}
			if !page.HasMore || !advanced {
				break
			}
		}
		if grew {
			text = s.hardwareWindowText(group, raw)
			if len(text) > hardwareWaitBufferBytes {
				text = tailUTF8(text, hardwareWaitBufferBytes)
				result.truncated = true
			}
		}
		if match != nil && match(text) {
			result.matched = true
			break
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			result.timedOut = match != nil
			break
		}
		timer := time.NewTimer(min(hardwareWaitPollInterval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			result.timedOut = match != nil
			result.text = text
			return result
		case <-timer.C:
		}
	}
	result.text = text
	return result
}

// hardwareWindowText renders retained received rows as one redacted,
// decoded and ANSI-stripped text, the way one history page would show them.
func (s *Server) hardwareWindowText(group domain.HardwareGroup, rows []domain.HardwareIOEvent) string {
	page := s.redactHardwareHistory(group, domain.HardwareIOPage{Items: slices.Clone(rows)})
	page = hardware.TextHistory(page)
	var joined strings.Builder
	for _, item := range page.Items {
		joined.WriteString(item.Data)
	}
	return hardware.StripANSI(joined.String())
}

func tailUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	value = value[len(value)-limit:]
	for len(value) > 0 && !utf8.RuneStart(value[0]) {
		value = value[1:]
	}
	return value
}

// boundedOutput returns at most hardwareWaitOutputBytes of the tail.
func boundedOutput(text string) (string, bool) {
	if len(text) <= hardwareWaitOutputBytes {
		return text, false
	}
	return tailUTF8(text, hardwareWaitOutputBytes), true
}

// hardwareExpectMatcher builds the expect matcher: a plain substring, or an
// RE2 expression (linear time, no backtracking) when regex is set.
func hardwareExpectMatcher(expect string, regex bool) (func(string) bool, string) {
	if expect == "" {
		if regex {
			return nil, "expect_regex needs expect"
		}
		return nil, ""
	}
	if len(expect) > hardwareExpectMaxBytes || strings.ContainsRune(expect, '\x00') {
		return nil, "expect must be at most 256 bytes"
	}
	if !regex {
		return func(text string) bool { return strings.Contains(text, expect) }, ""
	}
	pattern, err := regexp.Compile(expect)
	if err != nil {
		return nil, "expect is not a valid RE2 regular expression"
	}
	return pattern.MatchString, ""
}

// hardwareExecLocks serializes hardware_exec per bound terminal so two
// commands never interleave on one interactive shell.
var hardwareExecLocks sync.Map

func hardwareExecLock(taskID, hardwareID, transport string) *sync.Mutex {
	value, _ := hardwareExecLocks.LoadOrStore(taskID+"\x00"+hardwareID+"\x00"+transport, &sync.Mutex{})
	return value.(*sync.Mutex)
}

type hardwareExecInput struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	LineEnding     string `json:"line_ending"`
}

// limitedCapture keeps the first limit bytes and counts the rest.
type limitedCapture struct {
	buffer bytes.Buffer
	limit  int
	total  int64
}

func (capture *limitedCapture) Write(data []byte) (int, error) {
	capture.total += int64(len(data))
	if room := capture.limit - capture.buffer.Len(); room > 0 {
		capture.buffer.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}

// agentExecHardware runs one shell command on a bound, writable terminal
// device and returns its result directly. SSH uses a separate exec channel
// (exact exit status, separate stdout/stderr, the PTY is untouched). Serial,
// Telnet and raw TCP send the command to the interactive shell between two
// unique markers and wait for the end marker with the exit status. A missing
// end marker is reported as timed_out with the output received so far, never
// as success. ADB devices use hardware_adb_exec.
func (s *Server) agentExecHardware(writer http.ResponseWriter, request *http.Request) {
	if !s.bindAgentTask(writer, request) {
		return
	}
	task, group, transport, readOnly, ok := s.hardwareTarget(writer, request)
	if !ok {
		return
	}
	if readOnly {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "hardware_read_only", "message": "当前硬件组或 Task 为只读"})
		return
	}
	if s.hardware == nil {
		writeError(writer, http.StatusServiceUnavailable, "hardware_runtime_unavailable")
		return
	}
	var payload hardwareExecInput
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	command := strings.TrimSpace(payload.Command)
	if command == "" || len(payload.Command) > hardwareExecMaxCommandBytes || strings.ContainsAny(payload.Command, "\x00\r\n") || !utf8.ValidString(payload.Command) {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_command_invalid", "message": "command 必须是 1 到 4096 字节的单行文本"})
		return
	}
	timeoutSeconds := payload.TimeoutSeconds
	if timeoutSeconds == 0 {
		timeoutSeconds = hardwareExecDefaultTimeout
	}
	if timeoutSeconds < 1 || timeoutSeconds > hardwareExecMaxTimeout {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_timeout_invalid", "message": "timeout_seconds 必须在 1 到 120 之间"})
		return
	}
	switch payload.LineEnding {
	case "", "lf", "crlf", "cr":
	default:
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_command_invalid", "message": "line_ending 必须是 lf、crlf 或 cr"})
		return
	}
	protocol := hardwareProtocol(group, transport)
	if protocol == domain.HardwareProtocolADB {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_unavailable", "message": "ADB 设备请用 hardware_adb_exec"})
		return
	}
	lock := hardwareExecLock(task.ID, group.ID, transport)
	if !lock.TryLock() {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_exec_busy", "message": "该终端上已有命令在执行"})
		return
	}
	defer lock.Unlock()
	timeout := time.Duration(timeoutSeconds) * time.Second
	if protocol == domain.HardwareProtocolSSH {
		s.execHardwareSSH(writer, request, task, group, transport, command, timeout)
		return
	}
	s.execHardwareTerminal(writer, request, task, group, transport, command, payload.LineEnding, timeout)
}

func (s *Server) hardwarePassword(group domain.HardwareGroup) string {
	if group.CredentialRef == "" || s.secrets == nil {
		return ""
	}
	password, _ := s.secrets.Get(group.CredentialRef)
	return password
}

func (s *Server) execHardwareSSH(writer http.ResponseWriter, request *http.Request, task domain.Task, group domain.HardwareGroup, transport, command string, timeout time.Duration) {
	password := s.hardwarePassword(group)
	ctx, cancel := context.WithTimeout(request.Context(), timeout)
	defer cancel()
	stdout := &limitedCapture{limit: hardwareExecCaptureBytes}
	stderr := &limitedCapture{limit: hardwareExecCaptureBytes}
	startedAt := time.Now()
	exitCode, err := s.hardware.RunSSHCommand(ctx, hardware.ConnectRequest{
		TaskID: task.ID, HardwareID: group.ID, Transport: transport, Group: group, Password: password,
	}, command, stdout, stderr)
	timedOut := err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
	if err != nil && !timedOut {
		code := "hardware_exec_failed"
		if hardware.IsUnknownSSHHostKey(err) {
			code = "ssh_host_key_unknown"
		}
		s.audit(request, "task.hardware.exec_failed", "task", task.ID, map[string]any{"hardware_id": group.ID, "transport": transport, "mode": "ssh_exec", "error": code})
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": code, "message": hardware.RedactSecretText(err.Error(), password)})
		return
	}
	stdoutText, stdoutTruncated := redactedExecText(stdout, password)
	stderrText, stderrTruncated := redactedExecText(stderr, password)
	// Keep diagnostic stderr even when stdout fills the shared allowance.
	stderrText, stderrCut := boundedHead(stderrText, 6<<10)
	stdoutText, stdoutCut := boundedHead(stdoutText, hardwareWaitOutputBytes-len(stderrText))
	result := map[string]any{
		"ok": true, "mode": "ssh_exec", "completed": !timedOut, "timed_out": timedOut,
		"stdout": stdoutText, "stderr": stderrText,
		"stdout_truncated": stdoutTruncated || stdoutCut, "stderr_truncated": stderrTruncated || stderrCut,
		"stdout_bytes": stdout.total, "stderr_bytes": stderr.total,
		"duration_ms": time.Since(startedAt).Milliseconds(),
	}
	if !timedOut {
		result["exit_code"] = exitCode
	}
	s.audit(request, "task.hardware.exec", "task", task.ID, map[string]any{
		"hardware_id": group.ID, "transport": transport, "mode": "ssh_exec", "command_bytes": len(command),
		"timed_out": timedOut, "exit_code": exitCode, "stdout_bytes": stdout.total, "stderr_bytes": stderr.total,
	})
	writeJSON(writer, http.StatusOK, result)
}

// redactedExecText turns captured bytes into valid UTF-8 text with every
// credential occurrence masked.
func redactedExecText(capture *limitedCapture, password string) (string, bool) {
	text := strings.ToValidUTF8(capture.buffer.String(), "\uFFFD")
	return hardware.RedactSecretText(text, password), capture.total > int64(capture.buffer.Len())
}

func boundedHead(text string, limit int) (string, bool) {
	if limit < 0 {
		limit = 0
	}
	if len(text) <= limit {
		return text, false
	}
	return truncateUTF8(text, limit), true
}

const hardwareExecMarkerPrefix = "__AHA_X"

func (s *Server) execHardwareTerminal(writer http.ResponseWriter, request *http.Request, task domain.Task, group domain.HardwareGroup, transport, command, lineEnding string, timeout time.Duration) {
	status := s.hardware.Status(task.ID, group.ID, transport, false)
	if !status.Connected {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_not_connected", "message": "请先 hardware_connect"})
		return
	}
	switch status.LoginStatus {
	case "waiting", "username_sent", "credentials_sent":
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_login_pending", "message": "登录尚未完成，稍后重试"})
		return
	case "login_required", "failed", "timeout":
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_login_required", "message": "终端停在登录提示，先 hardware_login"})
		return
	}
	nonceBytes := make([]byte, 8)
	if _, err := rand.Read(nonceBytes); err != nil {
		writeError(writer, http.StatusInternalServerError, "hardware_exec_failed")
		return
	}
	nonce := hex.EncodeToString(nonceBytes)
	// The echoed command line holds `"__AHA_X""<nonce>_B"`; only the shell's
	// output joins the two halves, so an echo can never look like a marker.
	// The end marker closes with "_" so an exit status split across two
	// serial chunks ("_E:1" then "27_") is never read as complete early.
	// The command runs through eval of one single-quoted word: a trailing
	// ";" or "# comment" stays inside it and cannot break or swallow the end
	// marker, $? is the command's status, and everything stays on one input
	// line so the shell prints no prompt or echo between the markers. eval is
	// POSIX and exists in BusyBox ash, dash and bash.
	begin := hardwareExecMarkerPrefix + nonce + "_B"
	end := regexp.MustCompile(regexp.QuoteMeta(hardwareExecMarkerPrefix+nonce+"_E:") + `(-?[0-9]+)_`)
	line := `echo "` + hardwareExecMarkerPrefix + `""` + nonce + `_B"; eval ` + hardware.ShellQuote(command) + `; echo "` + hardwareExecMarkerPrefix + `""` + nonce + `_E:$?_"`
	if lineEnding == "" {
		lineEnding = "lf"
		if hardwareProtocol(group, transport) == domain.HardwareProtocolTelnet {
			lineEnding = "crlf"
		}
	}
	line += map[string]string{"lf": "\n", "crlf": "\r\n", "cr": "\r"}[lineEnding]
	source := "web"
	if claims, ok := agentClaimsFromContext(request.Context()); ok {
		source = "agent:" + claims.AgentID
	}
	before := s.hardwareLatestSequence(request.Context(), group, transport)
	startedAt := time.Now()
	if err := s.hardware.Send(task.ID, group.ID, transport, line, "text", source); err != nil {
		code := http.StatusConflict
		if errors.Is(err, hardware.ErrReadOnly) {
			code = http.StatusForbidden
		}
		writeJSON(writer, code, map[string]any{"ok": false, "error": hardwarePublicErrorCode(err, "hardware_send_failed"), "message": err.Error()})
		return
	}
	wait := s.hardwareWaitOutput(request.Context(), group, transport, before, timeout, func(text string) bool {
		return end.MatchString(text)
	})
	output, exitCode, completed := parseHardwareExecOutput(wait.text, begin, end)
	output, cut := boundedOutput(output)
	result := map[string]any{
		"ok": true, "mode": "terminal", "completed": completed, "timed_out": !completed,
		"output": output, "output_truncated": cut || wait.truncated,
		"before_after": before, "next_after": wait.nextAfter,
		"duration_ms": time.Since(startedAt).Milliseconds(),
	}
	if completed {
		result["exit_code"] = exitCode
	}
	s.audit(request, "task.hardware.exec", "task", task.ID, map[string]any{
		"hardware_id": group.ID, "transport": transport, "mode": "terminal", "command_bytes": len(command),
		"timed_out": !completed, "exit_code": exitCode,
	})
	writeJSON(writer, http.StatusOK, result)
}

// parseHardwareExecOutput extracts the command output between the begin
// marker line and the end marker line. Without an end marker it returns what
// arrived after the begin marker (or everything) and completed=false.
func parseHardwareExecOutput(text, begin string, end *regexp.Regexp) (string, int, bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	start := 0
	if index := strings.Index(text, begin); index >= 0 {
		start = index + len(begin)
		if newline := strings.IndexByte(text[start:], '\n'); newline >= 0 {
			start += newline + 1
		} else {
			start = len(text)
		}
	}
	match := end.FindStringSubmatchIndex(text[start:])
	if match == nil {
		return strings.Trim(text[start:], "\r\n"), 0, false
	}
	body := text[start : start+match[0]]
	exitCode, err := strconv.Atoi(text[start+match[2] : start+match[3]])
	if err != nil {
		return strings.Trim(body, "\r\n"), 0, false
	}
	return strings.TrimRight(strings.TrimLeft(body, "\r\n"), "\r\n"), exitCode, true
}

// hardwareProtocol names the concrete protocol of one transport.
func hardwareProtocol(group domain.HardwareGroup, transport string) string {
	if transport == domain.HardwareTransportSerial {
		return "serial"
	}
	if group.Network.Protocol == "" {
		return domain.HardwareProtocolTelnet
	}
	return group.Network.Protocol
}
