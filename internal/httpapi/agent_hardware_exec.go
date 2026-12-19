package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
	hardwareWaitPollInterval     = 50 * time.Millisecond
	hardwareWaitBufferBytes      = 256 << 10
	hardwareWaitOutputBytes      = 24 << 10
	hardwareSendMaxWait          = 15 * time.Second
	hardwareSendExpectWait       = 5 * time.Second
	hardwareExpectMaxBytes       = 256
	hardwareExecMaxCommandBytes  = 4096
	hardwareExecMaxBatchCommands = 10
	hardwareExecDefaultTimeout   = 30
	hardwareExecMaxTimeout       = 120
	hardwareExecCaptureBytes     = 1 << 20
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
	return boundedOutputLimit(text, hardwareWaitOutputBytes)
}

func boundedOutputLimit(text string, limit int) (string, bool) {
	if limit < 0 {
		limit = 0
	}
	if len(text) <= limit {
		return text, false
	}
	return tailUTF8(text, limit), true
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
	Command        string   `json:"command"`
	Commands       []string `json:"commands"`
	StopOnError    bool     `json:"stop_on_error"`
	AutoConnect    bool     `json:"auto_connect"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	LineEnding     string   `json:"line_ending"`
	Grep           string   `json:"grep"`
	GrepRegex      bool     `json:"grep_regex"`
	TailLines      int      `json:"tail_lines"`
}

type hardwareExecOutputFilter struct {
	Grep      string
	GrepRegex *regexp.Regexp
	TailLines int
}

func (f hardwareExecOutputFilter) active() bool {
	return f.Grep != "" || f.GrepRegex != nil || f.TailLines > 0
}

func (f hardwareExecOutputFilter) matches(line string) bool {
	switch {
	case f.GrepRegex != nil:
		return f.GrepRegex.MatchString(line)
	case f.Grep != "":
		return strings.Contains(line, f.Grep)
	default:
		return true
	}
}

type hardwareExecFilteredOutput struct {
	Text           string
	TotalLines     int
	MatchedLines   int
	LinesTruncated bool
}

func parseHardwareExecOutputFilter(grep string, grepRegex bool, tailLines int) (hardwareExecOutputFilter, string) {
	var filter hardwareExecOutputFilter
	if len(grep) > hardwareMCPMaxGrepBytes || strings.ContainsAny(grep, "\x00\r\n") {
		return filter, "grep 必须是 256 字节以内的单行文本"
	}
	if grepRegex {
		if grep == "" {
			return filter, "grep_regex 需要配合 grep 使用"
		}
		pattern, err := regexp.Compile(grep)
		if err != nil {
			return filter, "grep 不是合法的 RE2 正则表达式"
		}
		filter.GrepRegex = pattern
	} else {
		filter.Grep = grep
	}
	if tailLines < 0 || tailLines > hardwareMCPMaxTailLines {
		return filter, "tail_lines 必须在 1 到 2000 之间"
	}
	filter.TailLines = tailLines
	return filter, ""
}

func applyHardwareExecFilter(text string, filter hardwareExecOutputFilter) hardwareExecFilteredOutput {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if normalized == "" {
		return hardwareExecFilteredOutput{}
	}
	trimmed := strings.TrimSuffix(normalized, "\n")
	lines := strings.Split(trimmed, "\n")
	matched := make([]string, 0, len(lines))
	for _, line := range lines {
		if filter.matches(line) {
			matched = append(matched, line)
		}
	}
	matchedCount := len(matched)
	linesTruncated := false
	if filter.TailLines > 0 && len(matched) > filter.TailLines {
		matched = matched[len(matched)-filter.TailLines:]
		linesTruncated = true
	}
	return hardwareExecFilteredOutput{
		Text:           strings.Join(matched, "\n"),
		TotalLines:     len(lines),
		MatchedLines:   matchedCount,
		LinesTruncated: linesTruncated,
	}
}

func validHardwareExecCommand(raw string) (string, bool) {
	command := strings.TrimSpace(raw)
	if command == "" || len(raw) > hardwareExecMaxCommandBytes || strings.ContainsAny(raw, "\x00\r\n") || !utf8.ValidString(raw) {
		return "", false
	}
	return command, true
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

// agentExecHardware runs one shell command (or a sequential batch of 1..10
// commands) on a bound, writable terminal device and returns its result
// directly. SSH uses a separate exec channel (exact exit status, separate
// stdout/stderr, the PTY is untouched). Serial, Telnet and raw TCP send the
// command to the interactive shell between two unique markers and wait for the
// end marker with the exit status. A missing end marker is reported as
// timed_out with the output received so far, never as success. ADB devices use
// hardware_adb_exec.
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
	hasSingle := payload.Command != ""
	hasBatch := payload.Commands != nil
	if hasSingle && hasBatch {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_command_invalid", "message": "command 与 commands 不能同时提供"})
		return
	}
	if !hasSingle && !hasBatch {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_command_invalid", "message": "必须提供 command 或 commands"})
		return
	}
	var commands []string
	if hasBatch {
		if len(payload.Commands) < 1 || len(payload.Commands) > hardwareExecMaxBatchCommands {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_command_invalid", "message": "commands 数量必须在 1 到 10 之间"})
			return
		}
		commands = make([]string, 0, len(payload.Commands))
		for _, raw := range payload.Commands {
			cmd, valid := validHardwareExecCommand(raw)
			if !valid {
				writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_command_invalid", "message": "commands 中每条命令都必须是 1 到 4096 字节的单行文本"})
				return
			}
			commands = append(commands, cmd)
		}
	} else {
		cmd, valid := validHardwareExecCommand(payload.Command)
		if !valid {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_command_invalid", "message": "command 必须是 1 到 4096 字节的单行文本"})
			return
		}
		commands = []string{cmd}
	}
	filter, filterProblem := parseHardwareExecOutputFilter(payload.Grep, payload.GrepRegex, payload.TailLines)
	if filterProblem != "" {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "hardware_exec_filter_invalid", "message": filterProblem})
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
		if hasBatch {
			s.execHardwareSSHBatch(writer, request, task, group, transport, commands, payload.StopOnError, timeout, filter)
		} else {
			s.execHardwareSSH(writer, request, task, group, transport, commands[0], timeout, filter)
		}
		return
	}
	if !s.ensureTerminalReadyForExec(writer, request, task, group, transport, payload.AutoConnect, timeoutSeconds) {
		return
	}
	if hasBatch {
		s.execHardwareTerminalBatch(writer, request, task, group, transport, commands, payload.StopOnError, payload.LineEnding, timeout, filter)
		return
	}
	s.execHardwareTerminal(writer, request, task, group, transport, commands[0], payload.LineEnding, timeout, filter)
}

func (s *Server) ensureTerminalReadyForExec(writer http.ResponseWriter, request *http.Request, task domain.Task, group domain.HardwareGroup, transport string, autoConnect bool, timeoutSeconds int) bool {
	status := s.hardware.Status(task.ID, group.ID, transport, false)
	password := s.hardwarePassword(group)
	if !status.Connected {
		if !autoConnect {
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_not_connected", "message": "请先 hardware_connect"})
			return false
		}
		var err error
		status, err = s.hardware.Connect(request.Context(), hardware.ConnectRequest{
			TaskID: task.ID, HardwareID: group.ID, Transport: transport, Group: group,
			Password: password, ReadOnly: false,
		})
		if err != nil {
			code := "hardware_connect_failed"
			if hardware.IsUnknownSSHHostKey(err) {
				code = "ssh_host_key_unknown"
			}
			s.audit(request, "task.hardware.exec_failed", "task", task.ID, map[string]any{"hardware_id": group.ID, "transport": transport, "mode": "terminal", "error": code})
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": code, "message": hardware.RedactSecretText(err.Error(), password)})
			return false
		}
	}
	if !autoConnect {
		switch status.LoginStatus {
		case "waiting", "username_sent", "credentials_sent":
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_login_pending", "message": "登录尚未完成，稍后重试"})
			return false
		case "login_required", "failed", "timeout":
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_login_required", "message": "终端停在登录提示，先 hardware_login"})
			return false
		}
		return true
	}
	if status.LoginStatus == "authenticated" || status.LoginStatus == "not_configured" {
		return true
	}
	status, err := s.ensureHardwareLoggedIn(request.Context(), task.ID, group, transport, timeoutSeconds, false)
	if err != nil {
		httpStatus := http.StatusConflict
		if errors.Is(err, hardware.ErrReadOnly) {
			httpStatus = http.StatusForbidden
		}
		errCode := hardwarePublicErrorCode(err, "hardware_login_failed")
		if errors.Is(err, context.Canceled) {
			errCode = "operation_cancelled"
		} else if errors.Is(err, context.DeadlineExceeded) {
			errCode = "hardware_login_timeout"
		}
		s.audit(request, "task.hardware.exec_failed", "task", task.ID, map[string]any{"hardware_id": group.ID, "transport": transport, "mode": "terminal", "error": errCode})
		writeJSON(writer, httpStatus, map[string]any{"ok": false, "error": errCode, "message": hardware.RedactSecretText(err.Error(), password)})
		return false
	}
	if !status.Connected {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_connect_failed", "message": "设备在登录期间断开连接"})
		return false
	}
	switch status.LoginStatus {
	case "authenticated", "not_configured":
		return true
	case "failed":
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_login_failed", "message": "设备认证失败，请核对已保存凭据"})
		return false
	case "timeout":
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_login_timeout", "message": "设备自动登录超时"})
		return false
	default:
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "hardware_login_required", "message": "设备尚未完成登录"})
		return false
	}
}

func (s *Server) hardwarePassword(group domain.HardwareGroup) string {
	if group.CredentialRef == "" || s.secrets == nil {
		return ""
	}
	password, _ := s.secrets.Get(group.CredentialRef)
	return password
}

type sshExecOneResult struct {
	exitCode        int
	timedOut        bool
	stdout          string
	stderr          string
	stdoutTruncated bool
	stderrTruncated bool
	stdoutBytes     int64
	stderrBytes     int64
	filtered        hardwareExecFilteredOutput
	filterActive    bool
	durationMS      int64
}

func (s *Server) runOneSSHExec(ctx context.Context, task domain.Task, group domain.HardwareGroup, transport, password, command string, timeout time.Duration, filter hardwareExecOutputFilter, outputBudget int) (sshExecOneResult, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stdout := &limitedCapture{limit: hardwareExecCaptureBytes}
	stderr := &limitedCapture{limit: hardwareExecCaptureBytes}
	startedAt := time.Now()
	exitCode, err := s.hardware.RunSSHCommand(cmdCtx, hardware.ConnectRequest{
		TaskID: task.ID, HardwareID: group.ID, Transport: transport, Group: group, Password: password,
	}, command, stdout, stderr)
	timedOut := err != nil && errors.Is(cmdCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	if err != nil && !timedOut {
		return sshExecOneResult{}, err
	}
	stdoutText, stdoutTruncated := redactedExecText(stdout, password)
	stderrText, stderrTruncated := redactedExecText(stderr, password)
	var filtered hardwareExecFilteredOutput
	if filter.active() {
		filtered = applyHardwareExecFilter(stdoutText, filter)
		stdoutText = filtered.Text
		stdoutTruncated = stdoutTruncated || filtered.LinesTruncated
	}
	stderrCap := min(6<<10, outputBudget/4)
	if stderrCap < 1024 {
		stderrCap = min(1024, outputBudget)
	}
	stderrText, stderrCut := boundedHead(stderrText, stderrCap)
	stdoutText, stdoutCut := boundedHead(stdoutText, max(0, outputBudget-len(stderrText)))
	return sshExecOneResult{
		exitCode:        exitCode,
		timedOut:        timedOut,
		stdout:          stdoutText,
		stderr:          stderrText,
		stdoutTruncated: stdoutTruncated || stdoutCut,
		stderrTruncated: stderrTruncated || stderrCut,
		stdoutBytes:     stdout.total,
		stderrBytes:     stderr.total,
		filtered:        filtered,
		filterActive:    filter.active(),
		durationMS:      time.Since(startedAt).Milliseconds(),
	}, nil
}

func (s *Server) execHardwareSSH(writer http.ResponseWriter, request *http.Request, task domain.Task, group domain.HardwareGroup, transport, command string, timeout time.Duration, filter hardwareExecOutputFilter) {
	password := s.hardwarePassword(group)
	res, err := s.runOneSSHExec(request.Context(), task, group, transport, password, command, timeout, filter, hardwareWaitOutputBytes)
	if err != nil {
		code := "hardware_exec_failed"
		if hardware.IsUnknownSSHHostKey(err) {
			code = "ssh_host_key_unknown"
		} else if errors.Is(err, context.Canceled) {
			code = "operation_cancelled"
		}
		s.audit(request, "task.hardware.exec_failed", "task", task.ID, map[string]any{"hardware_id": group.ID, "transport": transport, "mode": "ssh_exec", "error": code})
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": code, "message": hardware.RedactSecretText(err.Error(), password)})
		return
	}
	result := map[string]any{
		"ok": true, "mode": "ssh_exec", "completed": !res.timedOut, "timed_out": res.timedOut,
		"stdout": res.stdout, "stderr": res.stderr,
		"stdout_truncated": res.stdoutTruncated, "stderr_truncated": res.stderrTruncated,
		"stdout_bytes": res.stdoutBytes, "stderr_bytes": res.stderrBytes,
		"duration_ms": res.durationMS,
	}
	if !res.timedOut {
		result["exit_code"] = res.exitCode
	}
	if res.filterActive {
		result["total_lines"] = res.filtered.TotalLines
		result["matched_lines"] = res.filtered.MatchedLines
		result["lines_truncated"] = res.filtered.LinesTruncated
	}
	s.audit(request, "task.hardware.exec", "task", task.ID, map[string]any{
		"hardware_id": group.ID, "transport": transport, "mode": "ssh_exec", "command_bytes": len(command),
		"timed_out": res.timedOut, "exit_code": res.exitCode, "stdout_bytes": res.stdoutBytes, "stderr_bytes": res.stderrBytes,
	})
	writeJSON(writer, http.StatusOK, result)
}

func (s *Server) execHardwareSSHBatch(writer http.ResponseWriter, request *http.Request, task domain.Task, group domain.HardwareGroup, transport string, commands []string, stopOnError bool, timeout time.Duration, filter hardwareExecOutputFilter) {
	password := s.hardwarePassword(group)
	startedAt := time.Now()
	perCmdBudget := max(4<<10, min(hardwareWaitOutputBytes, (48<<10)/len(commands)))
	results := make([]map[string]any, 0, len(commands))
	completedCommands := 0
	anyTimedOut := false
	stoppedEarly := false
	for index, command := range commands {
		if request.Context().Err() != nil {
			stoppedEarly = true
			break
		}
		res, err := s.runOneSSHExec(request.Context(), task, group, transport, password, command, timeout, filter, perCmdBudget)
		if err != nil {
			code := "hardware_exec_failed"
			if hardware.IsUnknownSSHHostKey(err) {
				code = "ssh_host_key_unknown"
			} else if errors.Is(err, context.Canceled) {
				code = "operation_cancelled"
			}
			s.audit(request, "task.hardware.exec_failed", "task", task.ID, map[string]any{"hardware_id": group.ID, "transport": transport, "mode": "ssh_exec", "error": code})
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": code, "message": hardware.RedactSecretText(err.Error(), password)})
			return
		}
		entry := map[string]any{
			"command":          command,
			"output":           res.stdout,
			"output_truncated": res.stdoutTruncated,
			"completed":        !res.timedOut,
			"timed_out":        res.timedOut,
			"duration_ms":      res.durationMS,
		}
		if !res.timedOut {
			entry["exit_code"] = res.exitCode
			completedCommands++
		} else {
			anyTimedOut = true
		}
		if res.stderr != "" {
			entry["stderr"] = res.stderr
			entry["stderr_truncated"] = res.stderrTruncated
		}
		if res.filterActive {
			entry["total_lines"] = res.filtered.TotalLines
			entry["matched_lines"] = res.filtered.MatchedLines
			entry["lines_truncated"] = res.filtered.LinesTruncated
		}
		results = append(results, entry)
		if stopOnError && (res.timedOut || res.exitCode != 0) {
			if index < len(commands)-1 {
				stoppedEarly = true
			}
			break
		}
	}
	s.audit(request, "task.hardware.exec", "task", task.ID, map[string]any{
		"hardware_id": group.ID, "transport": transport, "mode": "ssh_exec",
		"command_count": len(commands), "completed_commands": completedCommands,
		"stopped_early": stoppedEarly, "timed_out": anyTimedOut,
	})
	response := map[string]any{
		"ok":                 true,
		"mode":               "ssh_exec",
		"completed":          !anyTimedOut && !stoppedEarly && completedCommands == len(commands),
		"timed_out":          anyTimedOut,
		"stopped_early":      stoppedEarly,
		"total_commands":     len(commands),
		"completed_commands": completedCommands,
		"results":            results,
		"duration_ms":        time.Since(startedAt).Milliseconds(),
	}
	fitHardwareExecBatchResponse(request.Context(), response)
	writeJSON(writer, http.StatusOK, response)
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

type terminalExecOneResult struct {
	output          string
	outputTruncated bool
	exitCode        int
	completed       bool
	beforeAfter     int64
	nextAfter       int64
	filtered        hardwareExecFilteredOutput
	filterActive    bool
	durationMS      int64
}

func (s *Server) runOneTerminalExec(ctx context.Context, task domain.Task, group domain.HardwareGroup, transport, command, lineEnding, source string, timeout time.Duration, filter hardwareExecOutputFilter, outputBudget int) (terminalExecOneResult, error) {
	nonceBytes := make([]byte, 8)
	if _, err := rand.Read(nonceBytes); err != nil {
		return terminalExecOneResult{}, err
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
	before := s.hardwareLatestSequence(ctx, group, transport)
	startedAt := time.Now()
	if err := s.hardware.Send(task.ID, group.ID, transport, line, "text", source); err != nil {
		return terminalExecOneResult{}, err
	}
	wait := s.hardwareWaitOutput(ctx, group, transport, before, timeout, func(text string) bool {
		return end.MatchString(text)
	})
	output, exitCode, completed := parseHardwareExecOutput(wait.text, begin, end)
	var filtered hardwareExecFilteredOutput
	linesTruncated := false
	if filter.active() {
		filtered = applyHardwareExecFilter(output, filter)
		output = filtered.Text
		linesTruncated = filtered.LinesTruncated
	}
	output, cut := boundedOutputLimit(output, outputBudget)
	return terminalExecOneResult{
		output:          output,
		outputTruncated: cut || wait.truncated || linesTruncated,
		exitCode:        exitCode,
		completed:       completed,
		beforeAfter:     before,
		nextAfter:       wait.nextAfter,
		filtered:        filtered,
		filterActive:    filter.active(),
		durationMS:      time.Since(startedAt).Milliseconds(),
	}, nil
}

func (s *Server) execHardwareTerminal(writer http.ResponseWriter, request *http.Request, task domain.Task, group domain.HardwareGroup, transport, command, lineEnding string, timeout time.Duration, filter hardwareExecOutputFilter) {
	source := "web"
	if claims, ok := agentClaimsFromContext(request.Context()); ok {
		source = "agent:" + claims.AgentID
	}
	res, err := s.runOneTerminalExec(request.Context(), task, group, transport, command, lineEnding, source, timeout, filter, hardwareWaitOutputBytes)
	if err != nil {
		code := http.StatusConflict
		if errors.Is(err, hardware.ErrReadOnly) {
			code = http.StatusForbidden
		}
		writeJSON(writer, code, map[string]any{"ok": false, "error": hardwarePublicErrorCode(err, "hardware_send_failed"), "message": err.Error()})
		return
	}
	result := map[string]any{
		"ok": true, "mode": "terminal", "completed": res.completed, "timed_out": !res.completed,
		"output": res.output, "output_truncated": res.outputTruncated,
		"before_after": res.beforeAfter, "next_after": res.nextAfter,
		"duration_ms": res.durationMS,
	}
	if res.completed {
		result["exit_code"] = res.exitCode
	}
	if res.filterActive {
		result["total_lines"] = res.filtered.TotalLines
		result["matched_lines"] = res.filtered.MatchedLines
		result["lines_truncated"] = res.filtered.LinesTruncated
	}
	s.audit(request, "task.hardware.exec", "task", task.ID, map[string]any{
		"hardware_id": group.ID, "transport": transport, "mode": "terminal", "command_bytes": len(command),
		"timed_out": !res.completed, "exit_code": res.exitCode,
	})
	writeJSON(writer, http.StatusOK, result)
}

func (s *Server) execHardwareTerminalBatch(writer http.ResponseWriter, request *http.Request, task domain.Task, group domain.HardwareGroup, transport string, commands []string, stopOnError bool, lineEnding string, timeout time.Duration, filter hardwareExecOutputFilter) {
	source := "web"
	if claims, ok := agentClaimsFromContext(request.Context()); ok {
		source = "agent:" + claims.AgentID
	}
	startedAt := time.Now()
	perCmdBudget := max(4<<10, min(hardwareWaitOutputBytes, (48<<10)/len(commands)))
	before := s.hardwareLatestSequence(request.Context(), group, transport)
	nextAfter := before
	results := make([]map[string]any, 0, len(commands))
	completedCommands := 0
	anyTimedOut := false
	stoppedEarly := false
	for index, command := range commands {
		if request.Context().Err() != nil {
			stoppedEarly = true
			break
		}
		res, err := s.runOneTerminalExec(request.Context(), task, group, transport, command, lineEnding, source, timeout, filter, perCmdBudget)
		if err != nil {
			code := http.StatusConflict
			if errors.Is(err, hardware.ErrReadOnly) {
				code = http.StatusForbidden
			}
			writeJSON(writer, code, map[string]any{"ok": false, "error": hardwarePublicErrorCode(err, "hardware_send_failed"), "message": err.Error()})
			return
		}
		if res.nextAfter > nextAfter {
			nextAfter = res.nextAfter
		}
		entry := map[string]any{
			"command":          command,
			"output":           res.output,
			"output_truncated": res.outputTruncated,
			"completed":        res.completed,
			"timed_out":        !res.completed,
			"duration_ms":      res.durationMS,
		}
		if res.completed {
			entry["exit_code"] = res.exitCode
			completedCommands++
		} else {
			anyTimedOut = true
		}
		if res.filterActive {
			entry["total_lines"] = res.filtered.TotalLines
			entry["matched_lines"] = res.filtered.MatchedLines
			entry["lines_truncated"] = res.filtered.LinesTruncated
		}
		results = append(results, entry)
		if stopOnError && (!res.completed || res.exitCode != 0) {
			if index < len(commands)-1 {
				stoppedEarly = true
			}
			break
		}
	}
	s.audit(request, "task.hardware.exec", "task", task.ID, map[string]any{
		"hardware_id": group.ID, "transport": transport, "mode": "terminal",
		"command_count": len(commands), "completed_commands": completedCommands,
		"stopped_early": stoppedEarly, "timed_out": anyTimedOut,
	})
	response := map[string]any{
		"ok":                 true,
		"mode":               "terminal",
		"completed":          !anyTimedOut && !stoppedEarly && completedCommands == len(commands),
		"timed_out":          anyTimedOut,
		"stopped_early":      stoppedEarly,
		"total_commands":     len(commands),
		"completed_commands": completedCommands,
		"results":            results,
		"before_after":       before,
		"next_after":         nextAfter,
		"duration_ms":        time.Since(startedAt).Milliseconds(),
	}
	fitHardwareExecBatchResponse(request.Context(), response)
	writeJSON(writer, http.StatusOK, response)
}

type agentHardwareMCPRequestIDKey struct{}

func withAgentHardwareMCPRequestID(ctx context.Context, id json.RawMessage) context.Context {
	return context.WithValue(ctx, agentHardwareMCPRequestIDKey{}, id)
}

func agentHardwareMCPRequestID(ctx context.Context) json.RawMessage {
	if id, ok := ctx.Value(agentHardwareMCPRequestIDKey{}).(json.RawMessage); ok && len(id) > 0 {
		return id
	}
	return hardwareExecWorstCaseRequestID
}

// hardwareExecWorstCaseRequestID models the worst-case 256-byte JSON string ID
// under Go's json.Marshal HTML escaping (254 '<' bytes expand 6x to \u003c).
var hardwareExecWorstCaseRequestID = json.RawMessage(`"` + strings.Repeat("<", agentHardwareMCPMaxRequestIDBytes-2) + `"`)

// fitHardwareExecBatchResponse enforces the 64 KiB complete MCP JSON-RPC
// response cap on batch hardware_exec results, accounting for the actual
// JSON-RPC request ID (or the worst-case HTML-escaped 256-byte ID), command
// echoes, JSON metadata and double-escaping inside the MCP text block.
func fitHardwareExecBatchResponse(ctx context.Context, response map[string]any) {
	requestID := agentHardwareMCPRequestID(ctx)
	fits := func() bool {
		inner, err := json.Marshal(response)
		if err != nil {
			return false
		}
		return hardwareMCPResponseSize(requestID, inner) <= agentHardwareMCPMaxResponseBytes
	}
	if fits() {
		return
	}
	response["truncated"] = true
	results, ok := response["results"].([]map[string]any)
	if !ok || len(results) == 0 {
		return
	}

	origCommands := make([]string, len(results))
	origOutputs := make([]string, len(results))
	origStderrs := make([]string, len(results))
	origOutTrunc := make([]bool, len(results))
	origErrTrunc := make([]bool, len(results))
	maxOutputLen := 0
	maxCmdLen := 0
	for i, entry := range results {
		origCommands[i], _ = entry["command"].(string)
		origOutputs[i], _ = entry["output"].(string)
		origStderrs[i], _ = entry["stderr"].(string)
		origOutTrunc[i], _ = entry["output_truncated"].(bool)
		origErrTrunc[i], _ = entry["stderr_truncated"].(bool)
		if len(origOutputs[i]) > maxOutputLen {
			maxOutputLen = len(origOutputs[i])
		}
		if len(origStderrs[i]) > maxOutputLen {
			maxOutputLen = len(origStderrs[i])
		}
		if len(origCommands[i]) > maxCmdLen {
			maxCmdLen = len(origCommands[i])
		}
	}

	applyCommandLimit := func(limit int) {
		for i, entry := range results {
			if len(origCommands[i]) > limit {
				trimmed := truncateUTF8(origCommands[i], limit)
				if limit > 3 {
					trimmed = truncateUTF8(origCommands[i], limit-3) + "…"
				}
				entry["command"] = trimmed
				entry["command_truncated"] = true
			} else {
				entry["command"] = origCommands[i]
				delete(entry, "command_truncated")
			}
		}
	}

	applyOutputLimit := func(limit int) {
		for i, entry := range results {
			if len(origOutputs[i]) > limit {
				entry["output"] = truncateUTF8(origOutputs[i], limit)
				entry["output_truncated"] = true
			} else {
				entry["output"] = origOutputs[i]
				entry["output_truncated"] = origOutTrunc[i]
			}
			if origStderrs[i] != "" {
				if len(origStderrs[i]) > limit {
					entry["stderr"] = truncateUTF8(origStderrs[i], limit)
					entry["stderr_truncated"] = true
				} else {
					entry["stderr"] = origStderrs[i]
					entry["stderr_truncated"] = origErrTrunc[i]
				}
			}
		}
	}

	// Stage 1: Trim oversized echoed commands first (<= 512 bytes each) so real
	// command outputs keep as much budget as possible.
	const preferredCmdCap = 512
	if maxCmdLen > preferredCmdCap {
		applyCommandLimit(preferredCmdCap)
		if fits() {
			return
		}
	}

	// Stage 2: Binary-search the largest per-entry output/stderr cap that fits.
	applyOutputLimit(0)
	if fits() {
		low, high, best := 0, maxOutputLen, 0
		for low <= high {
			mid := low + (high-low)/2
			applyOutputLimit(mid)
			if fits() {
				best = mid
				low = mid + 1
			} else {
				high = mid - 1
			}
		}
		applyOutputLimit(best)
		return
	}

	// Stage 3: Even empty outputs exceed the cap (e.g. heavy escaping in
	// commands); binary-search the command cap down to 0 so the response fits.
	low, high, best := 0, min(maxCmdLen, preferredCmdCap), 0
	for low <= high {
		mid := low + (high-low)/2
		applyCommandLimit(mid)
		if fits() {
			best = mid
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	applyCommandLimit(best)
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
