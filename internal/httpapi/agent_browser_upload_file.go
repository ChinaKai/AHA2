package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func (s *Server) agentBrowserUploadFile(writer http.ResponseWriter, request *http.Request) {
	if s.app == nil {
		writeError(writer, http.StatusServiceUnavailable, "agent_api_unavailable")
		return
	}
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok || claims.TaskID == "" {
		writeError(writer, http.StatusUnauthorized, "agent_capability_invalid")
		return
	}
	call, err := s.app.AgentDomainCallContext(request.Context(), claims, "browser", true)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	if !s.app.AgentBrowserMCPWriteAllowed(request.Context(), call) || s.app.AgentBrowserMCPChannelBound(request.Context(), call) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	service, grant, ok := s.agentBrowserGrantTarget(writer, request)
	if !ok {
		return
	}
	if !grant.Has(domain.BrowserCapabilityFiles) {
		writeErrorDetail(writer, http.StatusForbidden, "browser_capability_denied", "当前授权不包含能力：files")
		return
	}

	var payload struct {
		Ref   string   `json:"ref"`
		X     *int     `json:"x"`
		Y     *int     `json:"y"`
		Paths []string `json:"paths"`
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 32<<10)
	if err := decodeJSONLimit(request, &payload, 32<<10); err != nil {
		writeErrorDetail(writer, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if len(payload.Paths) < 1 || len(payload.Paths) > browser.MaxUploadFiles {
		writeErrorDetail(writer, http.StatusBadRequest, "browser_upload_invalid", "文件数量必须在 1 到 5 之间")
		return
	}

	limit := s.attachmentLimit
	if limit <= 0 || limit > browser.MaxUploadStreamBytes {
		limit = workspace.DefaultScratchAttachmentBytes
	}
	target := browser.HostUploadStreamTarget{
		Ref: strings.TrimSpace(payload.Ref),
		X:   payload.X,
		Y:   payload.Y,
	}
	producer := func(ctx context.Context, emit func(filename string, reader io.Reader) error) error {
		for _, rawPath := range payload.Paths {
			if err := s.app.StreamAgentBrowserUploadFile(ctx, call, rawPath, limit, func(_ context.Context, name string, reader io.Reader) error {
				return emit(name, reader)
			}); err != nil {
				return err
			}
		}
		return nil
	}

	result, uploadErr := service.UploadStream(
		request.Context(),
		browserActor(request),
		grant.ID,
		request.PathValue("tab"),
		target,
		len(payload.Paths),
		limit,
		producer,
	)
	status, code := browserUploadFileStatus(uploadErr)
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), time.Second)
	defer cancel()
	s.audit(request.WithContext(auditCtx), "agent.browser_upload_file", "browser_task_grant", grant.ID, map[string]any{
		"grant_id":    grant.ID,
		"file_count":  result.FileCount,
		"total_bytes": result.TotalBytes,
		"result":      code,
	})
	if uploadErr != nil {
		var typed *browser.Error
		if errors.As(uploadErr, &typed) {
			writeBrowserFailure(writer, uploadErr)
			return
		}
		writeError(writer, status, code)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "upload": result})
}

func browserUploadFileStatus(err error) (int, string) {
	if err == nil {
		return http.StatusOK, "ok"
	}
	var typed *browser.Error
	if errors.As(err, &typed) {
		code := strings.TrimSpace(typed.Code)
		if code == "" {
			code = "browser_upload_failed"
		}
		status := typed.Status
		if status < 400 || status >= 600 {
			status = http.StatusBadGateway
		}
		return status, code
	}
	switch {
	case errors.Is(err, workspace.ErrAttachmentUploadPath):
		return http.StatusBadRequest, "browser_upload_path_invalid"
	case errors.Is(err, workspace.ErrAttachmentUploadSource):
		return http.StatusNotFound, "browser_upload_file_unavailable"
	case errors.Is(err, workspace.ErrAttachmentUploadSize):
		return http.StatusRequestEntityTooLarge, "browser_upload_too_large"
	case errors.Is(err, workspace.ErrAttachmentUploadUnsupported):
		return http.StatusNotImplemented, "browser_upload_workspace_unsupported"
	case errors.Is(err, workspace.ErrAttachmentUploadInterrupted),
		errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, io.ErrUnexpectedEOF):
		return http.StatusRequestTimeout, "browser_upload_transfer_interrupted"
	default:
		return http.StatusInternalServerError, "browser_upload_failed"
	}
}
