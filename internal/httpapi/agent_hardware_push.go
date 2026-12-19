package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"path"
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
	hardwarePushCleanupTimeout           = 5 * time.Second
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

// validHardwareRemoteFilePath requires a canonical absolute POSIX file path
// without trailing slash, empty segments, "." or ".." segments, or control chars.
func validHardwareRemoteFilePath(remote string) bool {
	if !strings.HasPrefix(remote, "/") || strings.HasSuffix(remote, "/") ||
		len(remote) > hardwareMaterializeMaxPathBytes ||
		strings.ContainsAny(remote, "\x00\r\n") || !utf8.ValidString(remote) {
		return false
	}
	segments := strings.Split(remote[1:], "/")
	if len(segments) == 0 {
		return false
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func hardwarePushTempPath(remote string) (string, error) {
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return path.Join(path.Dir(remote), ".aha2-push-"+hex.EncodeToString(nonce)+".tmp"), nil
}

// agentPushHardwareFile is the Agent HTTP & MCP handler for hardware_file_push.
// It streams one regular file from the Task workspace or the calling Agent's
// scratch directory to a bound, writable ADB or SSH device via a same-directory
// temporary file, verifies remote size, and atomically replaces the destination.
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
	case "invalid_arguments", "hardware_transport_invalid", "hardware_push_unavailable", "hardware_push_path_invalid", "hardware_remote_file_invalid":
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
	if !validHardwareRemoteFilePath(remote) {
		return nil, pushError("invalid_arguments", "remote_path must be a clean absolute file path on the device without '.' or '..' segments")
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
	tmpRemote, err := hardwarePushTempPath(remote)
	if err != nil {
		return nil, pushError("hardware_push_failed", "could not allocate remote staging path")
	}

	var transferred int64
	var shaHex string
	var confirmed bool
	streamErr := s.app.StreamAgentHardwarePushFile(ctx, call, input.SourcePath, limit, timeout+5*time.Second, func(streamCtx context.Context, _ string, reader io.Reader) error {
		// Read the first chunk before contacting the device so a missing,
		// unsafe, symlinked or oversize source file never touches the device.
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

		quotedRemote := hardware.ShellQuote(remote)
		quotedTmp := hardware.ShellQuote(tmpRemote)
		switch input.Target {
		case "ssh_push":
			password := s.hardwarePassword(group)
			request := hardware.ConnectRequest{
				TaskID: call.Task.ID, HardwareID: group.ID, Transport: transport, Group: group, Password: password,
			}
			cleanupSSH := func() {
				cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), hardwarePushCleanupTimeout)
				defer cleanCancel()
				_, _ = s.hardware.RunSSHCommand(cleanCtx, request, "rm -f "+quotedTmp, io.Discard, io.Discard)
			}
			cmdCtx, cancel := context.WithTimeout(streamCtx, timeout)
			defer cancel()
			stdout := &limitedCapture{limit: 256}
			stderr := &limitedCapture{limit: 2 << 10}
			writeCmd := "if [ -d " + quotedRemote + " ]; then exit 21; fi; cat > " + quotedTmp + " && wc -c < " + quotedTmp
			code, runErr := s.hardware.RunSSHCommandWithStdin(cmdCtx, request, writeCmd, counted, stdout, stderr)
			written, readErr := counted.snapshot()
			if readErr != nil {
				cleanupSSH()
				return readErr
			}
			if runErr != nil {
				if !hardware.IsUnknownSSHHostKey(runErr) {
					cleanupSSH()
				}
				return runErr
			}
			if code == 21 {
				return pushError("hardware_remote_file_invalid", "remote_path must not be an existing directory")
			}
			if code != 0 {
				cleanupSSH()
				return pushError("hardware_push_failed", "remote device rejected file write")
			}
			remoteSize, parseErr := strconv.ParseInt(strings.TrimSpace(stdout.buffer.String()), 10, 64)
			if parseErr != nil || remoteSize != written {
				cleanupSSH()
				return pushError("hardware_push_verify_failed", "remote file size confirmation failed")
			}
			mvCmd := "if [ -d " + quotedRemote + " ]; then rm -f " + quotedTmp + "; exit 21; fi; mv -f " + quotedTmp + " " + quotedRemote
			mvCode, mvErr := s.hardware.RunSSHCommand(cmdCtx, request, mvCmd, io.Discard, io.Discard)
			if mvErr != nil {
				cleanupSSH()
				return mvErr
			}
			if mvCode == 21 {
				return pushError("hardware_remote_file_invalid", "remote_path must not be an existing directory")
			}
			if mvCode != 0 {
				cleanupSSH()
				return pushError("hardware_push_failed", "remote device rejected atomic file replace")
			}
			transferred = written
			shaHex = hex.EncodeToString(hasher.Sum(nil))
			confirmed = true
			return nil

		case "adb_push":
			connection, target := adbStreamTarget(group)
			cleanupADB := func() {
				cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), hardwarePushCleanupTimeout)
				defer cleanCancel()
				_, _ = s.streamADB(cleanCtx, connection, target, []string{"shell", "rm -f " + quotedTmp}, io.Discard, hardwarePushCleanupTimeout)
			}
			cmdCtx, cancel := context.WithTimeout(streamCtx, timeout)
			defer cancel()
			dirRes, dirErr := s.streamADB(cmdCtx, connection, target, []string{"shell", "if [ -d " + quotedRemote + " ]; then exit 21; fi"}, io.Discard, hardwareMaterializeCheckTimeout)
			if dirErr != nil {
				return dirErr
			}
			if dirRes.ExitCode == 21 {
				return pushError("hardware_remote_file_invalid", "remote_path must not be an existing directory")
			}
			if dirRes.ExitCode != 0 {
				return pushError("hardware_push_failed", "remote ADB device check failed")
			}
			res, runErr := s.streamADBInput(cmdCtx, connection, target, []string{"exec-in", "cat > " + quotedTmp}, counted, nil, timeout)
			written, readErr := counted.snapshot()
			if readErr != nil {
				cleanupADB()
				return readErr
			}
			if runErr != nil {
				cleanupADB()
				return runErr
			}
			if res.ExitCode != 0 {
				cleanupADB()
				return pushError("hardware_push_failed", "remote ADB device rejected file write")
			}
			remoteSize, checkErr := s.adbRemoteFileSize(cmdCtx, connection, target, tmpRemote)
			if checkErr != nil || remoteSize != written {
				cleanupADB()
				return pushError("hardware_push_verify_failed", "remote ADB file size confirmation failed")
			}
			mvCmd := "if [ -d " + quotedRemote + " ]; then rm -f " + quotedTmp + "; exit 21; fi; mv -f " + quotedTmp + " " + quotedRemote
			mvRes, mvErr := s.streamADB(cmdCtx, connection, target, []string{"shell", mvCmd}, io.Discard, hardwareMaterializeCheckTimeout)
			if mvErr != nil {
				cleanupADB()
				return mvErr
			}
			if mvRes.ExitCode == 21 {
				return pushError("hardware_remote_file_invalid", "remote_path must not be an existing directory")
			}
			if mvRes.ExitCode != 0 {
				cleanupADB()
				return pushError("hardware_push_failed", "remote ADB atomic file replace failed")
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
