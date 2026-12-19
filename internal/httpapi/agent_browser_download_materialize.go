package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func (s *Server) agentBrowserDownloadMaterialize(writer http.ResponseWriter, request *http.Request) {
	if s.app == nil {
		writeError(writer, http.StatusServiceUnavailable, "agent_api_unavailable")
		return
	}
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok || claims.TaskID == "" {
		writeError(writer, http.StatusUnauthorized, "agent_capability_invalid")
		return
	}
	call, err := s.app.AgentDomainCallContext(request.Context(), claims, "browser", false)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	if s.app.AgentBrowserMCPChannelBound(request.Context(), call) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	if request.Body != nil {
		raw, readErr := io.ReadAll(http.MaxBytesReader(writer, request.Body, 4096))
		if readErr != nil {
			writeError(writer, http.StatusBadRequest, "invalid_json")
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			if trimmed[0] != '{' {
				writeError(writer, http.StatusBadRequest, "invalid_json")
				return
			}
			var empty struct{}
			dec := json.NewDecoder(bytes.NewReader(trimmed))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&empty); err != nil || dec.Decode(&struct{}{}) != io.EOF {
				writeError(writer, http.StatusBadRequest, "invalid_json")
				return
			}
		}
	}
	service, grant, ok := s.agentBrowserGrantTarget(writer, request)
	if !ok {
		return
	}
	downloadID := strings.TrimSpace(request.PathValue("download"))
	file, err := service.Download(request.Context(), browserActor(request), grant.ID, downloadID)
	if err != nil {
		writeBrowserFailure(writer, err)
		return
	}
	if file.Body != nil {
		defer file.Body.Close()
	}

	writer.Header().Set("Cache-Control", "private, no-store")
	result, matErr := s.app.MaterializeAgentBrowserDownload(
		request.Context(), call, downloadID, file.Download.Filename, file.Body, file.Download.Size, s.attachmentLimit,
	)
	status, code := browserDownloadMaterializeStatus(matErr)
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), time.Second)
	defer cancel()
	s.audit(request.WithContext(auditCtx), "agent.browser_download.materialize", "browser_task_grant", grant.ID, map[string]any{
		"grant_id":    grant.ID,
		"download_id": downloadID,
		"size":        result.Size,
		"result":      code,
	})
	if code != "ok" {
		writeError(writer, status, code)
		return
	}
	writeJSON(writer, status, map[string]any{
		"ok":         true,
		"path":       result.Path,
		"filename":   result.Filename,
		"size":       result.Size,
		"sha256":     result.SHA256,
		"media_type": result.MediaType,
	})
}

func browserDownloadMaterializeStatus(err error) (int, string) {
	switch {
	case err == nil:
		return http.StatusOK, "ok"
	case errors.Is(err, workspace.ErrScratchAttachmentTooLarge):
		return http.StatusRequestEntityTooLarge, "browser_download_too_large"
	case errors.Is(err, workspace.ErrScratchAttachmentUnsupported):
		return http.StatusNotImplemented, "browser_download_workspace_unsupported"
	case errors.Is(err, workspace.ErrScratchAttachmentDestination):
		return http.StatusConflict, "browser_download_scratch_unavailable"
	case errors.Is(err, workspace.ErrScratchAttachmentIntegrity),
		errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, io.ErrUnexpectedEOF):
		return http.StatusRequestTimeout, "browser_download_transfer_interrupted"
	default:
		return http.StatusInternalServerError, "browser_download_materialize_failed"
	}
}
