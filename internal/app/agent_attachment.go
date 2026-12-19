package app

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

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

func (s *Service) StreamAgentBrowserUploadFile(ctx context.Context, call AgentCallContext, rawPath string, limit int64, consume func(context.Context, string, io.Reader) error) error {
	return s.streamAgentWorkspaceFile(ctx, call, rawPath, limit, 0, consume)
}

// StreamAgentHardwarePushFile streams one regular file from the Task workspace
// or the calling Agent's scratch directory through the shared traversal- and
// symlink-safe workspace streamer using the caller's timeout.
func (s *Service) StreamAgentHardwarePushFile(ctx context.Context, call AgentCallContext, rawPath string, limit int64, timeout time.Duration, consume func(context.Context, string, io.Reader) error) error {
	return s.streamAgentWorkspaceFile(ctx, call, rawPath, limit, timeout, consume)
}

func (s *Service) streamAgentWorkspaceFile(ctx context.Context, call AgentCallContext, rawPath string, limit int64, timeout time.Duration, consume func(context.Context, string, io.Reader) error) error {
	bound, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
	if err != nil {
		return workspace.ErrAttachmentUploadSource
	}
	relativePath, err := normalizeAgentBrowserUploadPath(bound, workDir, call.Task.ID, call.Turn.AgentID, rawPath)
	if err != nil {
		return err
	}
	return workspace.StreamWorkspaceAttachmentWithTimeout(ctx, bound, workDir, call.Task.ID, call.Turn.AgentID, relativePath, limit, timeout, consume)
}

func (s *Service) NormalizeAgentBrowserUploadPath(ctx context.Context, call AgentCallContext, rawPath string) (string, error) {
	bound, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
	if err != nil {
		return "", workspace.ErrAttachmentUploadSource
	}
	return normalizeAgentBrowserUploadPath(bound, workDir, call.Task.ID, call.Turn.AgentID, rawPath)
}

// normalizeAgentBrowserUploadPath accepts a Task-relative forward-slash path
// (including `.aha2-context/<task>/scratch/<agent>/...`) OR an exact path
// inside the calling Agent's own AgentScratchDir (such as the `path` returned
// by `browser_download_materialize` / `attachment_materialize`). All other
// absolute paths or traversal segments are rejected downstream by
// workspace.StreamWorkspaceAttachment.
func normalizeAgentBrowserUploadPath(bound domain.Workspace, workDir, taskID, agentID, rawPath string) (string, error) {
	if rawPath == "" {
		return "", workspace.ErrAttachmentUploadPath
	}
	scratchDir, err := workspace.AgentScratchDir(bound, workDir, taskID, agentID)
	if err == nil && scratchDir != "" {
		var suffix string
		matched := false
		if bound.Transport == "native" && runtime.GOOS == "windows" {
			prefix := strings.TrimRight(filepath.Clean(scratchDir), `\/`)
			cleanRaw := strings.ReplaceAll(rawPath, "/", `\`)
			if len(cleanRaw) > len(prefix)+1 && strings.EqualFold(cleanRaw[:len(prefix)], prefix) && cleanRaw[len(prefix)] == '\\' {
				suffix = strings.ReplaceAll(cleanRaw[len(prefix)+1:], `\`, "/")
				matched = true
			}
		} else {
			prefix := strings.TrimRight(scratchDir, "/")
			if strings.HasPrefix(rawPath, prefix+"/") {
				suffix = rawPath[len(prefix)+1:]
				matched = true
			}
		}
		if matched {
			if suffix == "" {
				return "", workspace.ErrAttachmentUploadPath
			}
			return ".aha2-context/" + taskID + "/scratch/" + agentID + "/" + suffix, nil
		}
	}
	return rawPath, nil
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

// AgentHardwareFileMaterialization is a hardware_file_materialize result.
type AgentHardwareFileMaterialization struct {
	workspace.ScratchAttachment
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
}

// errHardwareStreamAbandoned stops a producer whose destination gave up.
var errHardwareStreamAbandoned = errors.New("scratch destination stopped reading")

// MaterializeAgentHardwareFile streams produced device content of unknown size
// into scratch/<agent-id>/hardware-files/<hardware-id>_<random>/<filename> of
// the Task Workspace (native, WSL or SSH) through the shared scratch stream
// used by browser downloads. A fresh directory per call means an earlier file
// is never replaced. A producer failure is reported when it is what ended the
// stream, and the producer has always finished before this returns. The
// content is never returned.
func (s *Service) MaterializeAgentHardwareFile(ctx context.Context, call AgentCallContext, hardwareID, filename string, limit int64, timeout time.Duration, produce func(context.Context, io.Writer) error) (AgentHardwareFileMaterialization, error) {
	segment, ok := workspace.SanitizeScratchSegment(domain.NewID(hardwareID))
	if !ok || workspace.SanitizeScratchFilename(filename, "") != filename {
		return AgentHardwareFileMaterialization{}, workspace.ErrScratchAttachmentDestination
	}
	if limit <= 0 || limit > workspace.MaxScratchAttachmentBytes {
		return AgentHardwareFileMaterialization{}, workspace.ErrScratchAttachmentTooLarge
	}
	boundWorkspace, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
	if err != nil {
		return AgentHardwareFileMaterialization{}, workspace.ErrScratchAttachmentDestination
	}
	produceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, writer := io.Pipe()
	var produceErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		produceErr = produce(produceCtx, writer)
		_ = writer.CloseWithError(produceErr)
	}()
	result, err := workspace.MaterializeScratchStream(ctx, boundWorkspace, workDir, call.Task.ID, call.Turn.AgentID, reader, workspace.ScratchStreamRequest{
		Subdirs:      []string{"hardware-files", segment},
		Filename:     filename,
		ExpectedSize: -1,
		Limit:        limit,
		Timeout:      timeout,
	})
	_ = reader.CloseWithError(errHardwareStreamAbandoned)
	cancel()
	<-done
	// The producer's error is the cause only when it is what the destination
	// read; a producer stopped because the destination gave up (limit,
	// timeout, unsafe path) keeps the destination's error.
	if produceErr != nil && (err == nil || errors.Is(err, produceErr)) {
		err = produceErr
	}
	return AgentHardwareFileMaterialization{ScratchAttachment: result.ScratchAttachment, Filename: filename, MediaType: result.MediaType}, err
}
