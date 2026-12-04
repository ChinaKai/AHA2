package httpapi

import (
	"database/sql"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/store"
)

const maxAttachmentBytes int64 = store.MaxAttachmentBytes

// maxMultipartMemory is the in-memory multipart threshold, not the upload cap.
// Anything larger spills to a temporary file, so the 200MiB request does not
// also sit in memory as a multipart buffer while it is being read.
const maxMultipartMemory int64 = 32 << 20

// taskAttachmentSizeValid keeps the boundary in one place so tests can assert
// it without allocating a 200MiB buffer.
func taskAttachmentSizeValid(size int64) bool {
	return size >= 1 && size <= maxAttachmentBytes
}

func (s *Server) uploadTaskAttachment(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	if s.rejectRetiredChannelTaskWrite(writer, request, taskID) {
		return
	}
	if s.rejectCompletedTaskWrite(writer, request, taskID) {
		return
	}
	if _, err := s.store.Task(request.Context(), taskID); err != nil {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	s.createTaskAttachment(writer, request, taskID, "attachment.upload")
}

func (s *Server) uploadAgentAttachment(writer http.ResponseWriter, request *http.Request) {
	claims, _ := agentClaimsFromContext(request.Context())
	call, err := s.app.AgentCallContext(request.Context(), claims, false)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	s.createTaskAttachment(writer, request, call.Task.ID, "agent.attachment.upload")
}

func (s *Server) createTaskAttachment(writer http.ResponseWriter, request *http.Request, taskID, auditAction string) {
	request.Body = http.MaxBytesReader(writer, request.Body, maxAttachmentBytes+(1<<20))
	if err := request.ParseMultipartForm(maxMultipartMemory); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_attachment")
		return
	}
	file, header, err := request.FormFile("file")
	if err != nil {
		writeError(writer, http.StatusBadRequest, "attachment_required")
		return
	}
	defer file.Close()
	// Known limitation: this still buffers the whole upload (up to the 200MiB
	// cap) for hashing and storage. maxMultipartMemory only avoids a second
	// in-memory multipart copy; true streaming-to-disk hashing is a follow-up.
	content, err := io.ReadAll(io.LimitReader(file, maxAttachmentBytes+1))
	if err != nil || !taskAttachmentSizeValid(int64(len(content))) {
		writeError(writer, http.StatusBadRequest, "invalid_attachment_size")
		return
	}
	mediaType := strings.TrimSpace(header.Header.Get("Content-Type"))
	if value, _, parseErr := mime.ParseMediaType(mediaType); parseErr == nil {
		mediaType = value
	}
	if mediaType == "" || mediaType == "application/octet-stream" {
		mediaType = http.DetectContentType(content)
	}
	item, err := s.store.CreateAttachment(request.Context(), taskID, header.Filename, mediaType, content, time.Now().UTC())
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "create_attachment_failed", "message": err.Error()})
		return
	}
	auditData := map[string]any{"task_id": taskID, "media_type": item.MediaType, "size": item.Size}
	if claims, ok := agentClaimsFromContext(request.Context()); ok {
		auditData["turn_id"] = claims.TurnID
	}
	s.audit(request, auditAction, "attachment", item.ID, auditData)
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "attachment": item})
}

func (s *Server) taskAttachmentContent(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	attachmentID := request.PathValue("attachment")
	claims, agentRequest := agentClaimsFromContext(request.Context())
	// A Task capability may only read its own Task's attachments. Returning
	// 404 for a foreign Task keeps the endpoint from confirming that another
	// Task's attachment exists.
	if agentRequest && claims.TaskID != taskID {
		s.audit(request, "agent.attachment.download", "attachment", attachmentID, map[string]any{
			"task_id": taskID, "capability_task_id": claims.TaskID, "result": "denied_cross_task",
		})
		writeError(writer, http.StatusNotFound, "attachment_not_found")
		return
	}
	// Attachment lookup is scoped to taskID, so a missing attachment and an
	// attachment owned by another Task are both a 404.
	item, err := s.store.Attachment(request.Context(), taskID, attachmentID)
	if err != nil {
		if agentRequest {
			s.audit(request, "agent.attachment.download", "attachment", attachmentID, map[string]any{
				"task_id": taskID, "result": "not_found",
			})
		}
		writeError(writer, http.StatusNotFound, "attachment_not_found")
		return
	}
	// Stream from the blob instead of loading it into memory; the content is
	// not subject to the 4MiB inline limit.
	file, err := s.store.OpenAttachmentContent(item)
	if err != nil {
		if agentRequest {
			s.audit(request, "agent.attachment.download", "attachment", attachmentID, map[string]any{
				"task_id": taskID, "result": "content_not_found",
			})
		}
		writeError(writer, http.StatusNotFound, "attachment_content_not_found")
		return
	}
	defer file.Close()
	if agentRequest {
		s.audit(request, "agent.attachment.download", "attachment", item.ID, map[string]any{
			"task_id": item.TaskID, "result": "ok",
		})
	}
	disposition := "attachment"
	switch item.MediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		disposition = "inline"
	}
	writer.Header().Set("Content-Type", item.MediaType)
	writer.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": item.Name}))
	writer.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(writer, request, item.Name, item.CreatedAt, file)
}

func (s *Server) deleteTaskAttachment(writer http.ResponseWriter, request *http.Request) {
	if s.rejectRetiredChannelTaskWrite(writer, request, request.PathValue("id")) {
		return
	}
	if s.rejectCompletedTaskWrite(writer, request, request.PathValue("id")) {
		return
	}
	err := s.store.DeleteDraftAttachment(request.Context(), request.PathValue("id"), request.PathValue("attachment"))
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, sql.ErrNoRows) {
			status = http.StatusNotFound
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": "delete_attachment_failed", "message": err.Error()})
		return
	}
	s.audit(request, "attachment.delete", "attachment", request.PathValue("attachment"), map[string]any{"task_id": request.PathValue("id")})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}
