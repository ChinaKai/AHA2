package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	hardwareFilePushMaxBytes       int64 = 64 << 20
	hardwareFilePushDefaultTimeout       = 120
	hardwareFilePushMaxTimeout           = 600
	hardwareFilePushFirstChunk           = 32 << 10
)

type hardwarePushInput struct {
	HardwareID     string `json:"hardware_id,omitempty"`
	Transport      string `json:"transport,omitempty"`
	Target         string `json:"target"`
	SourcePath     string `json:"source_path"`
	RemotePath     string `json:"remote_path"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

type countingHashReader struct {
	source io.Reader
	mu     sync.Mutex
	count  int64
	err    error
}

func (r *countingHashReader) Read(p []byte) (int, error) {
	n, err := r.source.Read(p)
	r.mu.Lock()
	r.count += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && r.err == nil {
		r.err = err
	}
	r.mu.Unlock()
	return n, err
}

func (r *countingHashReader) snapshot() (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count, r.err
}

// agentPushHardwareFile is the Agent HTTP & MCP handler for hardware_file_push.
// It streams one regular file from the Task workspace or the calling Agent's
// scratch directory to a bound, writable ADB or SSH device, enforcing path
// safety, size limits, writable-Main authorization and remote size confirmation.
func (s *Server) agentPushHardwareFile(writer http.ResponseWriter, request *http.Request) {
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok || claims.TaskID == "" {
		writeError(writer, http.StatusUnauthorized, "agent_capability_invalid")
		return
	}
	call, err := s.app.AgentDomainCallContext(request.Context(), claims, "hardware", true)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	var input hardwarePushInput
	if err := decodeJSONLimit(request, &input, 128<<10); err != nil || input.HardwareID != "" || input.Transport != "" {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	input.Transport = strings.TrimSpace(request.URL.Query().Get("transport"))
	result, err := s.agentHardwarePush(request.Context(), call, strings.TrimSpace(request.PathValue("hardware")), input)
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
		writeJSON(writer, hardwarePushStatus(code), map[string]any{"ok": false, "error": code, "message": message})
		return
	}
	writeJSON(writer, http.StatusOK, result)
}

func hardwarePushStatus(code string) int {
	switch code {
	case "hardware_group_not_found", "hardware_push_file_unavailable":
		return http.StatusNotFound
	case "hardware_read_only", "agent_operation_forbidden":
		return http.StatusForbidden
	case "hardware_file_too_large":
		return http.StatusRequestEntityTooLarge
	case "invalid_arguments", "hardware_transport_invalid", "hardware_push_unavailable", "hardware_push_path_invalid":
		return http.StatusBadRequest
	case "hardware_push_workspace_unsupported":
		return http.StatusNotImplemented
	case "hardware_timeout":
		return http.StatusRequestTimeout
	case "hardware_runtime_unavailable":
		return http.StatusServiceUnavailable
	default:
		return http.StatusConflict
	}
}

func pushError(code, message string) error {
	return &hardwareMCPError{code: code, message: message}
}

func (s *Server) agentHardwarePush(ctx context.Context, call app.AgentCallContext, hardwareID string, input hardwarePushInput) (result map[string]any, err error) {
	startedAt := time.Now()
	auditData := map[string]any{"hardware_id": hardwareID, "target": input.Target}
	defer func() {
		code := "ok"
		if err != nil {
			code, _ = hardwareMCPErrorCode(err)
		} else {
			auditData["size"] = result["size"]
			auditData["confirmed"] = result["confirmed"]
		}
		auditData["result"] = code
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		s.audit((&http.Request{Header: http.Header{}}).WithContext(auditCtx), "agent.hardware.push", "task", call.Task.ID, auditData)
	}()

	if !agentHardwareMCPIDPattern.MatchString(hardwareID) {
		return nil, pushError("invalid_arguments", "hardware_id must be a bound hardware ID")
	}
	group, err := s.store.HardwareGroup(ctx, call.Task.ID, hardwareID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, pushError("hardware_group_not_found", "hardware group is not bound to this Task")
	}
	if err != nil {
		return nil, err
	}
	if call.Task.Status.Terminal() || call.Task.ReadOnly || !group.Writable() {
		return nil, &agentOperationError{Status: http.StatusForbidden, Code: "hardware_read_only"}
	}
	transport := input.Transport
	if transport == "" {
		transport = domain.HardwareTransportNetwork
	}
	if transport != domain.HardwareTransportNetwork || !group.Supports(transport) {
		return nil, pushError("hardware_transport_invalid", "file push needs the network transport of an ADB or SSH device")
	}
	protocol := hardwareProtocol(group, transport)
	switch input.Target {
	case "adb_push":
		if protocol != domain.HardwareProtocolADB {
			return nil, pushError("hardware_push_unavailable", "adb_push needs an ADB device; use ssh_push for SSH")
		}
	case "ssh_push":
		if protocol != domain.HardwareProtocolSSH {
			return nil, pushError("hardware_push_unavailable", "ssh_push needs an SSH device; use adb_push for ADB")
		}
		if s.hardware == nil {
			return nil, pushError("hardware_runtime_unavailable", "hardware runtime is unavailable")
		}
	default:
		return nil, pushError("invalid_arguments", "target must be adb_push or ssh_push")
	}
	remote := input.RemotePath
	if !strings.HasPrefix(remote, "/") || strings.HasSuffix(remote, "/") || len(remote) > hardwareMaterializeMaxPathBytes ||
		strings.ContainsAny(remote, "\x00\r\n") || !utf8.ValidString(remote) {
		return nil, pushError("invalid_arguments", "remote_path must be an absolute file path on the device")
	}
	if input.SourcePath == "" || len(input.SourcePath) > workspace.MaxAttachmentUploadPath {
		return nil, pushError("hardware_push_path_invalid", "source_path must be a safe path inside the Task workspace or your scratch")
	}
	timeoutSeconds := input.TimeoutSeconds
	if timeoutSeconds == 0 {
		timeoutSeconds = hardwareFilePushDefaultTimeout
	}
	if timeoutSeconds < 1 || timeoutSeconds > hardwareFilePushMaxTimeout {
		return nil, pushError("invalid_arguments", "timeout_seconds must be between 1 and 600")
	}
	timeout := time.Duration(timeoutSeconds) * time.Second
	limit := hardwareFilePushMaxBytes
	if s.attachmentLimit > 0 && s.attachmentLimit < limit {
		limit = s.attachmentLimit
	}

	var transferred int64
	var shaHex string
	var confirmed bool
	streamErr := s.app.StreamAgentHardwarePushFile(ctx, call, input.SourcePath, limit, func(streamCtx context.Context, _ string, reader io.Reader) error {
		// Read the first chunk before contacting the device so a missing,
		// unsafe, symlinked or oversize source file never touches remote_path.
		firstBuf := make([]byte, hardwareFilePushFirstChunk)
		firstN, firstErr := reader.Read(firstBuf)
		if firstErr != nil && !errors.Is(firstErr, io.EOF) {
			return firstErr
		}
		if firstN == 0 {
			return workspace.ErrAttachmentUploadSize
		}
		var fullReader io.Reader
		if errors.Is(firstErr, io.EOF) {
			fullReader = bytes.NewReader(firstBuf[:firstN])
		} else {
			fullReader = io.MultiReader(bytes.NewReader(firstBuf[:firstN]), reader)
		}
		hasher := sha256.New()
		counted := &countingHashReader{source: io.TeeReader(fullReader, hasher)}

		quoted := hardware.ShellQuote(remote)
		switch input.Target {
		case "ssh_push":
			password := s.hardwarePassword(group)
			request := hardware.ConnectRequest{
				TaskID: call.Task.ID, HardwareID: group.ID, Transport: transport, Group: group, Password: password,
			}
			cmdCtx, cancel := context.WithTimeout(streamCtx, timeout)
			defer cancel()
			stdout := &limitedCapture{limit: 256}
			stderr := &limitedCapture{limit: 2 << 10}
			code, runErr := s.hardware.RunSSHCommandWithStdin(cmdCtx, request, "cat > "+quoted+" && wc -c < "+quoted, counted, stdout, stderr)
			written, readErr := counted.snapshot()
			if readErr != nil {
				return readErr
			}
			if runErr != nil {
				return runErr
			}
			if code != 0 {
				return pushError("hardware_push_failed", "remote device rejected file write")
			}
			remoteSize, parseErr := strconv.ParseInt(strings.TrimSpace(stdout.buffer.String()), 10, 64)
			if parseErr != nil || remoteSize != written {
				return pushError("hardware_push_verify_failed", "remote file size confirmation failed")
			}
			transferred = written
			shaHex = hex.EncodeToString(hasher.Sum(nil))
			confirmed = true
			return nil

		case "adb_push":
			connection, target := adbStreamTarget(group)
			cmdCtx, cancel := context.WithTimeout(streamCtx, timeout)
			defer cancel()
			res, runErr := s.streamADBInput(cmdCtx, connection, target, []string{"exec-in", "cat > " + quoted}, counted, nil, timeout)
			written, readErr := counted.snapshot()
			if readErr != nil {
				return readErr
			}
			if runErr != nil {
				return runErr
			}
			if res.ExitCode != 0 {
				return pushError("hardware_push_failed", "remote ADB device rejected file write")
			}
			remoteSize, checkErr := s.adbRemoteFileSize(cmdCtx, connection, target, remote)
			if checkErr != nil {
				return pushError("hardware_push_verify_failed", "remote ADB file could not be confirmed")
			}
			if remoteSize != written {
				return pushError("hardware_push_verify_failed", "remote ADB file size did not match transferred bytes")
			}
			transferred = written
			shaHex = hex.EncodeToString(hasher.Sum(nil))
			confirmed = true
			return nil
		default:
			return pushError("invalid_arguments", "target must be adb_push or ssh_push")
		}
	})
	if streamErr != nil {
		return nil, classifyPushError(streamErr)
	}
	return map[string]any{
		"ok":          true,
		"target":      input.Target,
		"remote_path": remote,
		"size":        transferred,
		"sha256":      shaHex,
		"confirmed":   confirmed,
		"duration_ms": time.Since(startedAt).Milliseconds(),
	}, nil
}

func classifyPushError(err error) error {
	var typed *hardwareMCPError
	switch {
	case errors.As(err, &typed):
		return err
	case errors.Is(err, workspace.ErrAttachmentUploadPath):
		return pushError("hardware_push_path_invalid", "source_path must be a safe path inside the Task workspace or your scratch")
	case errors.Is(err, workspace.ErrAttachmentUploadSource):
		return pushError("hardware_push_file_unavailable", "source file is unavailable, not a regular file, or unsafe")
	case errors.Is(err, workspace.ErrAttachmentUploadSize):
		return pushError("hardware_file_too_large", "source file must be between 1 byte and the push size limit")
	case errors.Is(err, workspace.ErrAttachmentUploadUnsupported):
		return pushError("hardware_push_workspace_unsupported", "file streaming is not supported on this workspace transport")
	case errors.Is(err, context.Canceled):
		return pushError("operation_cancelled", "file push was cancelled")
	case errors.Is(err, hardware.ErrADBStreamTimeout), errors.Is(err, context.DeadlineExceeded):
		return pushError("hardware_timeout", "file push timed out")
	case hardware.IsUnknownSSHHostKey(err):
		return pushError("ssh_host_key_unknown", "SSH host key is not trusted yet")
	default:
		return pushError("hardware_push_failed", "file push failed")
	}
}
