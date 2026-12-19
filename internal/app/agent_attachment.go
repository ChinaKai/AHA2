package app

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"regexp"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

var (
	ErrAgentAttachmentInvalidID = errors.New("invalid attachment ID")
	ErrAgentAttachmentNotFound  = errors.New("attachment not found in this Task")
	ErrAgentAttachmentBlob      = errors.New("attachment content is unavailable")
	agentAttachmentID           = regexp.MustCompile(`^attachment_(?:[0-9a-f]{20}|[0-9a-f]{64})$`)
)

type AgentAttachmentMaterialization struct {
	workspace.ScratchAttachment
	MediaType string `json:"media_type"`
}

type AgentBrowserDownloadMaterialization struct {
	workspace.ScratchAttachment
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
}

func (s *Service) MaterializeAgentBrowserDownload(ctx context.Context, call AgentCallContext, downloadID, filename string, source io.Reader, expectedSize, limit int64) (AgentBrowserDownloadMaterialization, error) {
	safeDownloadID, ok := workspace.SanitizeScratchSegment(downloadID)
	if !ok {
		return AgentBrowserDownloadMaterialization{}, workspace.ErrScratchAttachmentDestination
	}
	safeFilename := workspace.SanitizeScratchFilename(filename, "download.bin")
	if limit <= 0 || limit > workspace.MaxScratchAttachmentBytes || expectedSize > limit {
		return AgentBrowserDownloadMaterialization{
			ScratchAttachment: workspace.ScratchAttachment{Size: expectedSize},
			Filename:          safeFilename,
		}, workspace.ErrScratchAttachmentTooLarge
	}
	boundWorkspace, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
	if err != nil {
		return AgentBrowserDownloadMaterialization{}, workspace.ErrScratchAttachmentDestination
	}
	result, err := workspace.MaterializeScratchStream(ctx, boundWorkspace, workDir, call.Task.ID, call.Turn.AgentID, source, workspace.ScratchStreamRequest{
		Subdirs:      []string{"browser-downloads", safeDownloadID},
		Filename:     safeFilename,
		ExpectedSize: expectedSize,
		Limit:        limit,
	})
	return AgentBrowserDownloadMaterialization{
		ScratchAttachment: result.ScratchAttachment,
		Filename:          safeFilename,
		MediaType:         result.MediaType,
	}, err
}

func (s *Service) MaterializeAgentAttachment(ctx context.Context, call AgentCallContext, attachmentID string, limit int64) (AgentAttachmentMaterialization, error) {
	if !agentAttachmentID.MatchString(attachmentID) {
		return AgentAttachmentMaterialization{}, ErrAgentAttachmentInvalidID
	}
	item, err := s.store.Attachment(ctx, call.Task.ID, attachmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentAttachmentMaterialization{}, ErrAgentAttachmentNotFound
	}
	if err != nil {
		return AgentAttachmentMaterialization{}, err
	}
	if item.Size > limit {
		return AgentAttachmentMaterialization{ScratchAttachment: workspace.ScratchAttachment{Size: item.Size}}, workspace.ErrScratchAttachmentTooLarge
	}
	file, err := s.store.OpenAttachmentContent(item)
	if err != nil {
		return AgentAttachmentMaterialization{}, ErrAgentAttachmentBlob
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return AgentAttachmentMaterialization{}, ErrAgentAttachmentBlob
	}
	if info.Size() > limit {
		return AgentAttachmentMaterialization{ScratchAttachment: workspace.ScratchAttachment{Size: info.Size()}}, workspace.ErrScratchAttachmentTooLarge
	}

	boundWorkspace, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
	if err != nil {
		return AgentAttachmentMaterialization{}, workspace.ErrScratchAttachmentDestination
	}
	result, err := workspace.MaterializeScratchAttachment(ctx, boundWorkspace, workDir, call.Task.ID, call.Turn.AgentID, file, item.Size, item.SHA256, limit)
	return AgentAttachmentMaterialization{ScratchAttachment: result, MediaType: item.MediaType}, err
}

func (s *Service) UploadAgentAttachment(ctx context.Context, claims agentapi.Claims, relativePath string) (domain.Attachment, error) {
	call, err := s.agentWriteCallContext(ctx, claims)
	if err != nil {
		return domain.Attachment{}, err
	}
	bound, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
	if err != nil || bound.ReadOnly {
		return domain.Attachment{}, workspace.ErrAttachmentUploadSource
	}
	var result domain.Attachment
	err = workspace.StreamWorkspaceAttachment(ctx, bound, workDir, call.Task.ID, call.Turn.AgentID, relativePath, store.MaxAttachmentBytes,
		func(ctx context.Context, name string, reader io.Reader) error {
			var err error
			result, err = s.store.CreateAgentAttachmentUpload(ctx, call.Task.ID, call.Turn.ID, name, reader, s.now().UTC())
			return err
		})
	if errors.Is(err, store.ErrAttachmentTurnInactive) {
		err = ErrAgentTurnInactive
	}
	return result, err
}

func (s *Service) agentAttachmentWorkspace(ctx context.Context, task domain.Task) (domain.Workspace, string, error) {
	boundWorkspace, err := s.store.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		return domain.Workspace{}, "", err
	}
	if s.secrets != nil && !s.loadWorkspaceSSHPassword(&boundWorkspace) {
		return domain.Workspace{}, "", errors.New("workspace SSH credential unavailable")
	}
	workDir := task.TaskWorkspacePath
	if workDir == "" {
		workDir = boundWorkspace.RootPath
	}
	return boundWorkspace, workDir, nil
}
