package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	hardwareMaterializeDefaultTimeout = 120
	hardwareMaterializeMaxTimeout     = 600
	hardwareMaterializeMaxPathBytes   = 4096
	hardwareMaterializeCheckTimeout   = 30 * time.Second
)

// hardwareMaterializeInput is the argument shape shared by the MCP tool and
// the Agent HTTP route (which takes hardware_id from the path and transport
// from the query).
type hardwareMaterializeInput struct {
	HardwareID     string   `json:"hardware_id,omitempty"`
	Transport      string   `json:"transport,omitempty"`
	Source         string   `json:"source"`
	RemotePath     string   `json:"remote_path,omitempty"`
	Args           []string `json:"args,omitempty"`
	Filename       string   `json:"filename,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

func materializeError(code, message string) error {
	return &hardwareMCPError{code: code, message: message}
}

// agentMaterializeHardwareFile is the Agent HTTP route of
// hardware_file_materialize. Pulls are reads and work on read-only hardware;
// source adb_exec runs a device command and needs a writable call, exactly
// like hardware_adb_exec.
func (s *Server) agentMaterializeHardwareFile(writer http.ResponseWriter, request *http.Request) {
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok || claims.TaskID == "" {
		writeError(writer, http.StatusUnauthorized, "agent_capability_invalid")
		return
	}
	var input hardwareMaterializeInput
	if err := decodeJSONLimit(request, &input, 128<<10); err != nil || input.HardwareID != "" || input.Transport != "" {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	call, err := s.app.AgentDomainCallContext(request.Context(), claims, "hardware", input.Source == "adb_exec")
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	input.Transport = strings.TrimSpace(request.URL.Query().Get("transport"))
	result, err := s.agentHardwareMaterialize(request.Context(), call, func() bool { return true }, request.PathValue("hardware"), input)
	var operation *agentOperationError
	if errors.As(err, &operation) && operation.Status == http.StatusForbidden {
		writeError(writer, http.StatusForbidden, operation.Code)
		return
	}
	if errors.Is(err, app.ErrAgentCallForbidden) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	if err != nil {
		code, message := hardwareMCPErrorCode(err)
		writeJSON(writer, hardwareMaterializeStatus(code), map[string]any{"ok": false, "error": code, "message": message})
		return
	}
	writeJSON(writer, http.StatusOK, result)
}

func hardwareMaterializeStatus(code string) int {
	switch code {
	case "hardware_group_not_found":
		return http.StatusNotFound
	case "hardware_read_only", "agent_operation_forbidden":
		return http.StatusForbidden
	case "hardware_file_too_large":
		return http.StatusRequestEntityTooLarge
	case "invalid_arguments", "hardware_transport_invalid", "hardware_materialize_unavailable", "adb_command_not_allowed":
		return http.StatusBadRequest
	case "hardware_scratch_unsupported":
		return http.StatusNotImplemented
	case "hardware_timeout":
		return http.StatusRequestTimeout
	default:
		return http.StatusConflict
	}
}

// agentHardwareMaterialize streams one device file or command output into the
// calling Agent's scratch. writeAllowed is consulted only for source
// adb_exec. Neither the content nor any endpoint, serial or credential is
// returned or logged; the audit row carries sizes and the fixed result code.
func (s *Server) agentHardwareMaterialize(ctx context.Context, call app.AgentCallContext, writeAllowed func() bool, hardwareID string, input hardwareMaterializeInput) (result map[string]any, err error) {
	startedAt := time.Now()
	auditData := map[string]any{"hardware_id": hardwareID, "source": input.Source}
	defer func() {
		code := "ok"
		if err != nil {
			code, _ = hardwareMCPErrorCode(err)
		} else {
			auditData["size"] = result["size"]
		}
		auditData["result"] = code
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		s.audit((&http.Request{Header: http.Header{}}).WithContext(auditCtx), "agent.hardware.materialize", "task", call.Task.ID, auditData)
	}()
	if !agentHardwareMCPIDPattern.MatchString(hardwareID) {
		return nil, materializeError("invalid_arguments", "hardware_id must be a bound hardware ID")
	}
	// source adb_exec is device I/O: the same write gate as the other
	// hardware write tools runs before any lookup or device command, and a
	// denial is HTTP 403 on both MCP and HTTP.
	if input.Source == "adb_exec" && !writeAllowed() {
		return nil, fmt.Errorf("source adb_exec needs a writable Main call: %w", app.ErrAgentCallForbidden)
	}
	group, err := s.store.HardwareGroup(ctx, call.Task.ID, hardwareID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, materializeError("hardware_group_not_found", "hardware group is not bound to this Task")
	}
	if err != nil {
		return nil, err
	}
	transport := input.Transport
	if transport == "" {
		transport = domain.HardwareTransportNetwork
	}
	if transport != domain.HardwareTransportNetwork || !group.Supports(transport) {
		return nil, materializeError("hardware_transport_invalid", "materialize needs the network transport of an ADB or SSH device")
	}
	protocol := hardwareProtocol(group, transport)
	timeoutSeconds := input.TimeoutSeconds
	if timeoutSeconds == 0 {
		timeoutSeconds = hardwareMaterializeDefaultTimeout
	}
	if timeoutSeconds < 1 || timeoutSeconds > hardwareMaterializeMaxTimeout {
		return nil, materializeError("invalid_arguments", "timeout_seconds must be between 1 and 600")
	}
	timeout := time.Duration(timeoutSeconds) * time.Second
	filename := input.Filename
	if filename != "" {
		if workspace.SanitizeScratchFilename(filename, "") != filename {
			return nil, materializeError("invalid_arguments", "filename must be a plain file name: no path, '..', leading dot or reserved characters")
		}
	}
	var remote string
	if input.Source == "adb_pull" || input.Source == "ssh_pull" {
		remote = input.RemotePath
		if !strings.HasPrefix(remote, "/") || len(remote) > hardwareMaterializeMaxPathBytes || strings.ContainsAny(remote, "\x00\r\n") {
			return nil, materializeError("invalid_arguments", "remote_path must be an absolute path on the device")
		}
		if len(input.Args) > 0 {
			return nil, materializeError("invalid_arguments", "args are only for source adb_exec")
		}
		if filename == "" {
			filename = workspace.SanitizeScratchFilename(path.Base(remote), defaultMaterializeFilename(group.ID, input.Source, startedAt))
		}
	} else if input.RemotePath != "" {
		return nil, materializeError("invalid_arguments", "remote_path is only for adb_pull and ssh_pull")
	}
	limit := s.attachmentLimit
	if limit <= 0 {
		limit = workspace.DefaultScratchAttachmentBytes
	}
	exitCode := 0
	var stderrText string
	var produce func(context.Context, io.Writer) error
	switch input.Source {
	case "adb_pull", "adb_exec":
		if protocol != domain.HardwareProtocolADB {
			return nil, materializeError("hardware_materialize_unavailable", "adb sources need an ADB device; use ssh_pull for SSH")
		}
		connection, target := adbStreamTarget(group)
		args := []string{"exec-out", "cat " + hardware.ShellQuote(remote)}
		if input.Source == "adb_exec" {
			if call.Task.Status.Terminal() || call.Task.ReadOnly || !group.Writable() {
				return nil, &agentOperationError{Status: http.StatusForbidden, Code: "hardware_read_only"}
			}
			if !adbStreamArgsAllowed(group, input.Args) {
				return nil, materializeError("adb_command_not_allowed", "only device-scoped ADB commands are allowed")
			}
			args = input.Args
			if filename == "" {
				filename = defaultADBExecFilename(group.ID, input.Args, startedAt)
			}
		} else {
			size, checkErr := s.adbRemoteFileSize(ctx, connection, target, remote)
			if checkErr != nil {
				return nil, checkErr
			}
			if size > limit {
				return nil, materializeError("hardware_file_too_large", fmt.Sprintf("remote file is %d bytes; the limit is %d", size, limit))
			}
		}
		produce = func(produceCtx context.Context, output io.Writer) error {
			streamCtx, cancel := context.WithTimeout(produceCtx, timeout)
			defer cancel()
			result, runErr := s.streamADB(streamCtx, connection, target, args, output, timeout)
			exitCode = result.ExitCode
			stderrText = strings.ToValidUTF8(string(result.Stderr), "\uFFFD")
			if runErr != nil {
				return runErr
			}
			if input.Source == "adb_pull" && result.ExitCode != 0 {
				return materializeError("hardware_remote_file_invalid", "remote file could not be read")
			}
			return nil
		}
	case "ssh_pull":
		if protocol != domain.HardwareProtocolSSH {
			return nil, materializeError("hardware_materialize_unavailable", "ssh_pull needs an SSH device")
		}
		if s.hardware == nil {
			return nil, materializeError("hardware_runtime_unavailable", "hardware runtime is unavailable")
		}
		password := s.hardwarePassword(group)
		request := hardware.ConnectRequest{TaskID: call.Task.ID, HardwareID: group.ID, Transport: transport, Group: group, Password: password}
		size, checkErr := s.sshRemoteFileSize(ctx, request, remote)
		if checkErr != nil {
			return nil, checkErr
		}
		if size > limit {
			return nil, materializeError("hardware_file_too_large", fmt.Sprintf("remote file is %d bytes; the limit is %d", size, limit))
		}
		produce = func(produceCtx context.Context, output io.Writer) error {
			streamCtx, cancel := context.WithTimeout(produceCtx, timeout)
			defer cancel()
			stderr := &limitedCapture{limit: 2 << 10}
			code, runErr := s.hardware.RunSSHCommand(streamCtx, request, "cat "+hardware.ShellQuote(remote), output, stderr)
			exitCode = code
			if runErr != nil {
				return runErr
			}
			if code != 0 {
				return materializeError("hardware_remote_file_invalid", "remote file could not be read")
			}
			return nil
		}
	default:
		return nil, materializeError("invalid_arguments", "source must be adb_pull, adb_exec or ssh_pull")
	}
	if filename == "" {
		filename = defaultMaterializeFilename(group.ID, input.Source, startedAt)
	}
	// The scratch deadline trails the producer's so a slow device reports its
	// own timeout first.
	stream, err := s.app.MaterializeAgentHardwareFile(ctx, call, group.ID, filename, limit, timeout+5*time.Second, produce)
	if err != nil {
		return nil, classifyMaterializeError(err)
	}
	result = map[string]any{
		"ok": true, "source": input.Source, "path": stream.Path, "filename": stream.Filename,
		"size": stream.Size, "sha256": stream.SHA256, "media_type": stream.MediaType,
		"duration_ms": time.Since(startedAt).Milliseconds(),
	}
	if input.Source == "adb_exec" {
		result["exit_code"] = exitCode
		if stderrText != "" {
			text, _ := boundedHead(stderrText, 2<<10)
			result["stderr"] = text
		}
	}
	return result, nil
}

func classifyMaterializeError(err error) error {
	var typed *hardwareMCPError
	switch {
	case errors.As(err, &typed):
		return err
	case errors.Is(err, workspace.ErrScratchAttachmentTooLarge):
		return materializeError("hardware_file_too_large", "content exceeds the scratch limit; nothing was kept")
	case errors.Is(err, workspace.ErrScratchAttachmentUnsupported):
		return materializeError("hardware_scratch_unsupported", "scratch streaming is not supported on this workspace transport")
	case errors.Is(err, workspace.ErrScratchAttachmentDestination):
		return materializeError("hardware_scratch_unavailable", "agent scratch directory is unavailable or unsafe")
	case errors.Is(err, hardware.ErrADBStreamTimeout), errors.Is(err, context.DeadlineExceeded):
		return materializeError("hardware_timeout", "transfer did not finish in time; nothing was kept")
	case hardware.IsUnknownSSHHostKey(err):
		return materializeError("ssh_host_key_unknown", "SSH host key is not trusted yet")
	default:
		return materializeError("hardware_materialize_failed", "transfer failed; nothing was kept")
	}
}

// adbStreamTarget is the bound target: a USB serial, or host:port for
// network direct and wireless debugging.
func adbStreamTarget(group domain.HardwareGroup) (string, string) {
	switch {
	case group.Network.ADBUSB():
		return hardware.ADBStreamUSB, group.Network.ADBSerial
	case group.Network.ADBTCP():
		return hardware.ADBStreamTCP, net.JoinHostPort(group.Network.Host, strconv.Itoa(group.Network.Port))
	default:
		return hardware.ADBStreamWireless, net.JoinHostPort(group.Network.Host, strconv.Itoa(group.Network.Port))
	}
}

// adbStreamArgsAllowed applies the hardware_adb_exec device-scope policy.
// forward is refused here: its listener ownership is only tracked by
// hardware_adb_exec.
func adbStreamArgsAllowed(group domain.HardwareGroup, args []string) bool {
	if len(args) == 0 || len(args) > 64 {
		return false
	}
	total := 0
	for _, argument := range args {
		if strings.ContainsRune(argument, '\x00') || len(argument) > 4096 {
			return false
		}
		total += len(argument)
	}
	if total > 16*1024 {
		return false
	}
	command, parsed := parseADBCommand(args)
	target := net.JoinHostPort(group.Network.Host, strconv.Itoa(group.Network.Port))
	if group.Network.ADBUSB() {
		target = group.Network.ADBSerial
	}
	name := strings.ToLower(command.name)
	return parsed && !blockedADBHostCommands[name] && name != "forward" && !command.unsafeGlobalFlags &&
		(command.serial == "" || (!group.Network.ADBWireless() && command.serial == target))
}

func defaultADBExecFilename(hardwareID string, args []string, now time.Time) string {
	extension := ".bin"
	joined := strings.ToLower(strings.Join(args, " "))
	switch {
	case strings.Contains(joined, "screencap"):
		extension = ".png"
	case strings.Contains(joined, "screenrecord"):
		extension = ".mp4"
	case strings.Contains(joined, "logcat") || strings.Contains(joined, "dumpsys") || strings.Contains(joined, "getprop"):
		extension = ".txt"
	}
	return fmt.Sprintf("%s-adb-%s%s", hardwareID, now.UTC().Format("20060102T150405Z"), extension)
}

// adbRemoteFileSize confirms a readable regular file and returns its size.
// The path is single-quoted for the device shell, so it can never inject.
func (s *Server) adbRemoteFileSize(ctx context.Context, connection, target, remote string) (int64, error) {
	checkCtx, cancel := context.WithTimeout(ctx, hardwareMaterializeCheckTimeout)
	defer cancel()
	quoted := hardware.ShellQuote(remote)
	output := &limitedCapture{limit: 256}
	result, err := s.streamADB(checkCtx, connection, target, []string{"shell", "test -f " + quoted + " && test -r " + quoted + " && wc -c < " + quoted}, output, hardwareMaterializeCheckTimeout)
	if err != nil {
		return 0, classifyMaterializeError(err)
	}
	size, parseErr := strconv.ParseInt(strings.TrimSpace(output.buffer.String()), 10, 64)
	if result.ExitCode != 0 || parseErr != nil || size < 0 {
		return 0, materializeError("hardware_remote_file_invalid", "remote_path is not a readable regular file")
	}
	return size, nil
}

// sshRemoteFileSize does the same check over a separate SSH exec channel.
func (s *Server) sshRemoteFileSize(ctx context.Context, request hardware.ConnectRequest, remote string) (int64, error) {
	checkCtx, cancel := context.WithTimeout(ctx, hardwareMaterializeCheckTimeout)
	defer cancel()
	quoted := hardware.ShellQuote(remote)
	output := &limitedCapture{limit: 256}
	stderr := &limitedCapture{limit: 256}
	code, err := s.hardware.RunSSHCommand(checkCtx, request, "test -f "+quoted+" && test -r "+quoted+" && wc -c < "+quoted, output, stderr)
	if err != nil {
		return 0, classifyMaterializeError(err)
	}
	size, parseErr := strconv.ParseInt(strings.TrimSpace(output.buffer.String()), 10, 64)
	if code != 0 || parseErr != nil || size < 0 {
		return 0, materializeError("hardware_remote_file_invalid", "remote_path is not a readable regular file")
	}
	return size, nil
}

func defaultMaterializeFilename(hardwareID, source string, now time.Time) string {
	return fmt.Sprintf("%s-%s-%s.bin", hardwareID, strings.ReplaceAll(source, "_", "-"), now.UTC().Format("20060102T150405Z"))
}
