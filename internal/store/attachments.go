package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const maxAttachmentNameRunes = 180

// MaxAttachmentBytes is the per-file upload and cross-Task delivery limit.
const MaxAttachmentBytes = 200 << 20

var (
	ErrInvalidAttachmentSize  = errors.New("invalid attachment size")
	ErrAttachmentAlreadySent  = errors.New("attachment is already sent")
	ErrAttachmentTurnInactive = errors.New("attachment upload Turn is inactive")
)

func cleanAttachmentName(value string) string {
	value = filepath.Base(strings.TrimSpace(value))
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		if strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, value)
	value = strings.TrimRight(value, ". ")
	if value == "" || value == "." || value == ".." {
		value = "attachment"
	}
	runes := []rune(value)
	if len(runes) > maxAttachmentNameRunes {
		value = string(runes[:maxAttachmentNameRunes])
	}
	return value
}

func (s *Store) CreateAttachment(ctx context.Context, taskID, name, mediaType string, content []byte, now time.Time) (domain.Attachment, error) {
	return s.createAttachment(ctx, domain.NewID("attachment"), taskID, name, mediaType, content, now)
}

func (s *Store) CreateChannelAttachment(ctx context.Context, commandID, taskID, name, mediaType string, content []byte, now time.Time) (domain.Attachment, error) {
	digest := sha256.Sum256([]byte(commandID))
	return s.createAttachment(ctx, "attachment_"+hex.EncodeToString(digest[:]), taskID, name, mediaType, content, now)
}

func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaType string, content []byte, now time.Time) (domain.Attachment, error) {
	if len(content) == 0 {
		return domain.Attachment{}, fmt.Errorf("attachment is empty")
	}
	if _, err := s.Task(ctx, taskID); err != nil {
		return domain.Attachment{}, err
	}
	file, err := stageAttachment(bytes.NewReader(content), filepath.Join(s.dataDir, "attachments", "blobs"))
	if err != nil {
		return domain.Attachment{}, err
	}
	defer os.Remove(file)
	item := domain.Attachment{ID: id, TaskID: taskID, Name: name, MediaType: mediaType, CreatedAt: now}
	digest := sha256.Sum256(content)
	item.SHA256, item.Size = hex.EncodeToString(digest[:]), int64(len(content))
	return s.publishAttachment(ctx, item, "", file)
}

// CreateAgentAttachmentUpload stages and hashes the stream before publication.
// The upload's EOF must mean that the workspace confirmed the transfer.
func (s *Store) CreateAgentAttachmentUpload(ctx context.Context, taskID, turnID, name string, content io.Reader, now time.Time) (domain.Attachment, error) {
	if turnID == "" {
		return domain.Attachment{}, ErrAttachmentTurnInactive
	}
	source := bufio.NewReader(content)
	header, err := source.Peek(512)
	if err != nil && err != io.EOF {
		return domain.Attachment{}, err
	}
	if len(header) == 0 {
		return domain.Attachment{}, ErrInvalidAttachmentSize
	}
	mediaType := http.DetectContentType(header)
	hash := sha256.New()
	bounded := &io.LimitedReader{R: io.TeeReader(source, hash), N: MaxAttachmentBytes + 1}
	file, err := stageAttachment(bounded, filepath.Join(s.dataDir, "attachments", "blobs"))
	if err != nil {
		return domain.Attachment{}, err
	}
	defer os.Remove(file)
	if bounded.N == 0 {
		return domain.Attachment{}, ErrInvalidAttachmentSize
	}
	item := domain.Attachment{
		ID: domain.NewID("attachment"), TaskID: taskID, Name: name, MediaType: mediaType,
		Size: MaxAttachmentBytes + 1 - bounded.N, SHA256: hex.EncodeToString(hash.Sum(nil)), CreatedAt: now,
	}
	return s.publishAttachment(ctx, item, turnID, file)
}

func stageAttachment(source io.Reader, directory string) (string, error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(directory, ".upload-*")
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(file, source)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func (s *Store) publishAttachment(ctx context.Context, item domain.Attachment, turnID, stagedFile string) (domain.Attachment, error) {
	item.Name, item.MediaType = cleanAttachmentName(item.Name), strings.TrimSpace(item.MediaType)
	item.CreatedAt = item.CreatedAt.UTC()
	if item.MediaType == "" {
		item.MediaType = "application/octet-stream"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Attachment{}, err
	}
	defer tx.Rollback()
	if turnID != "" {
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM turns u JOIN tasks t ON t.id=u.task_id
			WHERE u.id=? AND u.task_id=? AND u.agent_id='main' AND u.status IN (?,?)
				AND t.status NOT IN (?,?,?))`, turnID, item.TaskID,
			domain.TurnStarting, domain.TurnRunning, domain.TaskCompleted, domain.TaskFailed, domain.TaskCancelled).Scan(&active)
		if err != nil {
			return domain.Attachment{}, err
		}
		if !active {
			return domain.Attachment{}, ErrAttachmentTurnInactive
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO attachments(id,task_id,message_id,name,media_type,size_bytes,sha256,created_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
		item.ID, item.TaskID, "", item.Name, item.MediaType, item.Size, item.SHA256, timeString(item.CreatedAt))
	if err != nil {
		return domain.Attachment{}, err
	}
	existing, err := taskAttachment(ctx, tx, item.TaskID, item.ID)
	if err != nil {
		return domain.Attachment{}, err
	}
	if existing.SHA256 != item.SHA256 || existing.Name != item.Name || existing.MediaType != item.MediaType {
		return domain.Attachment{}, fmt.Errorf("attachment content conflict")
	}
	directory := filepath.Join(s.dataDir, "attachments", "blobs", item.SHA256[:2])
	target := filepath.Join(directory, item.SHA256)
	installed := false
	if _, err := os.Stat(target); os.IsNotExist(err) {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return domain.Attachment{}, err
		}
		if err := os.Rename(stagedFile, target); err != nil {
			return domain.Attachment{}, err
		}
		installed = true
	} else if err != nil {
		return domain.Attachment{}, err
	}
	if err := tx.Commit(); err != nil {
		if installed {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			s.removeOrphanedAttachmentBlobs(cleanup, []string{item.SHA256})
		}
		return domain.Attachment{}, err
	}
	return existing, nil
}

func (s *Store) TurnOutputAttachments(ctx context.Context, taskID, turnID string) ([]domain.Attachment, error) {
	return turnOutputAttachments(ctx, s.db, taskID, turnID)
}

func turnOutputAttachments(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, taskID, turnID string) ([]domain.Attachment, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.id,a.task_id,a.message_id,a.name,a.media_type,a.size_bytes,a.sha256,a.created_at
		FROM attachments a JOIN conversation_items c ON a.message_id=c.id AND a.task_id=c.task_id
		WHERE a.task_id=? AND c.turn_id=? AND c.agent_id='main' ORDER BY c.sequence,a.created_at,a.id`, taskID, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Attachment
	for rows.Next() {
		item, err := scanAttachment(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func scanAttachment(scanner interface{ Scan(...any) error }) (domain.Attachment, error) {
	var item domain.Attachment
	var created string
	err := scanner.Scan(&item.ID, &item.TaskID, &item.MessageID, &item.Name, &item.MediaType, &item.Size, &item.SHA256, &created)
	item.CreatedAt = parseTime(created)
	return item, err
}

func (s *Store) Attachment(ctx context.Context, taskID, id string) (domain.Attachment, error) {
	return taskAttachment(ctx, s.db, taskID, id)
}

func (s *Store) ListTaskAttachments(ctx context.Context, taskID string) ([]domain.Attachment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,task_id,message_id,name,media_type,size_bytes,sha256,created_at FROM attachments WHERE task_id=? AND message_id<>'' ORDER BY created_at,id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Attachment{}
	for rows.Next() {
		item, scanErr := scanAttachment(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ListTaskAttachmentsIncludingDrafts returns both message-bound attachments and
// attachments uploaded for a Task but not yet sent with a message.
func (s *Store) ListTaskAttachmentsIncludingDrafts(ctx context.Context, taskID string) ([]domain.Attachment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,task_id,message_id,name,media_type,size_bytes,sha256,created_at FROM attachments WHERE task_id=? ORDER BY created_at,id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Attachment{}
	for rows.Next() {
		item, scanErr := scanAttachment(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) AttachmentContent(item domain.Attachment) ([]byte, error) {
	if len(item.SHA256) != 64 || strings.ContainsAny(item.SHA256, `/\\`) {
		return nil, fmt.Errorf("invalid attachment hash")
	}
	return os.ReadFile(filepath.Join(s.dataDir, "attachments", "blobs", item.SHA256[:2], item.SHA256))
}

// CloneAttachment creates a new, unbound attachment in the same Task that
// reuses the source attachment's content-addressed blob. The source row is
// never modified, so an attachment that is already bound to a message keeps
// that binding while the clone can be sent with a later message. The source
// lookup and the insert are both scoped to taskID, so an attachment owned by
// another Task is rejected with sql.ErrNoRows.
func (s *Store) CloneAttachment(ctx context.Context, taskID, sourceID string, now time.Time) (domain.Attachment, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Attachment{}, err
	}
	defer tx.Rollback()
	source, err := taskAttachment(ctx, tx, taskID, sourceID)
	if err != nil {
		return domain.Attachment{}, err
	}
	if len(source.SHA256) != 64 || strings.ContainsAny(source.SHA256, `/\\`) {
		return domain.Attachment{}, fmt.Errorf("invalid attachment hash")
	}
	blob := filepath.Join(s.dataDir, "attachments", "blobs", source.SHA256[:2], source.SHA256)
	if _, err := os.Stat(blob); err != nil {
		return domain.Attachment{}, fmt.Errorf("attachment content is missing: %w", err)
	}
	item := domain.Attachment{
		ID: domain.NewID("attachment"), TaskID: source.TaskID,
		Name: source.Name, MediaType: source.MediaType, Size: source.Size,
		SHA256: source.SHA256, CreatedAt: now.UTC(),
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO attachments(id,task_id,message_id,name,media_type,size_bytes,sha256,created_at) VALUES(?,?,'',?,?,?,?,?)`,
		item.ID, item.TaskID, item.Name, item.MediaType, item.Size, item.SHA256, timeString(item.CreatedAt)); err != nil {
		return domain.Attachment{}, err
	}
	return item, tx.Commit()
}

// OpenAttachmentContent opens the controlled blob for streaming. The caller
// must close it. The hash is validated as a path component, so no client
// supplied path can escape the blob directory.
func (s *Store) OpenAttachmentContent(item domain.Attachment) (*os.File, error) {
	if len(item.SHA256) != 64 || strings.ContainsAny(item.SHA256, `/\\`) {
		return nil, fmt.Errorf("invalid attachment hash")
	}
	return os.Open(filepath.Join(s.dataDir, "attachments", "blobs", item.SHA256[:2], item.SHA256))
}

// TaskMessageAttachmentSource is derived from the authorized caller by the
// message service. The pet may also bind an unsent attachment in the target
// Task for compatibility with existing pet uploads.
type TaskMessageAttachmentSource struct {
	TaskID            string
	Actor             string
	AllowTargetDrafts bool
}

type attachmentQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func taskAttachment(ctx context.Context, db attachmentQueryer, taskID, id string) (domain.Attachment, error) {
	return scanAttachment(db.QueryRowContext(ctx, `SELECT id,task_id,message_id,name,media_type,size_bytes,sha256,created_at FROM attachments WHERE id=? AND task_id=?`, id, taskID))
}

func (s *Store) ValidateDraftAttachments(ctx context.Context, taskID string, ids []string) error {
	return s.ValidateTaskMessageAttachments(ctx, taskID, ids, nil)
}

func (s *Store) ValidateTaskMessageAttachments(ctx context.Context, taskID string, ids []string, source *TaskMessageAttachmentSource) error {
	_, err := s.resolveMessageAttachments(ctx, s.db, taskID, ids, source)
	return err
}

func (s *Store) resolveMessageAttachments(ctx context.Context, db attachmentQueryer, taskID string, ids []string, source *TaskMessageAttachmentSource) ([]domain.Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > 8 {
		return nil, fmt.Errorf("at most 8 attachments are allowed")
	}
	seen := map[string]bool{}
	result := make([]domain.Attachment, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return nil, fmt.Errorf("invalid attachment selection")
		}
		seen[id] = true
		ownerTaskID := taskID
		if source != nil && !source.AllowTargetDrafts {
			ownerTaskID = source.TaskID
		}
		item, err := taskAttachment(ctx, db, ownerTaskID, id)
		if source != nil && source.AllowTargetDrafts && errors.Is(err, sql.ErrNoRows) {
			item, err = taskAttachment(ctx, db, source.TaskID, id)
		}
		if source != nil && errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("attachment_not_found")
		}
		if err != nil {
			return nil, fmt.Errorf("attachment %s: %w", id, err)
		}
		if item.TaskID != taskID {
			if err := s.validateTransferAttachment(item); err != nil {
				return nil, err
			}
		} else if item.MessageID != "" {
			return nil, ErrAttachmentAlreadySent
		}
		result = append(result, item)
	}
	return result, nil
}

func (s *Store) validateTransferAttachment(item domain.Attachment) error {
	if item.Size > MaxAttachmentBytes {
		return fmt.Errorf("attachment_too_large: maximum file size is 200 MiB")
	}
	file, err := s.OpenAttachmentContent(item)
	if err != nil {
		return fmt.Errorf("attachment_content_not_found")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("attachment_content_not_found")
	}
	if info.Size() > MaxAttachmentBytes {
		return fmt.Errorf("attachment_too_large: maximum file size is 200 MiB")
	}
	if item.Size < 1 || info.Size() != item.Size {
		return fmt.Errorf("attachment_integrity_failed")
	}
	return nil
}

func (s *Store) bindAttachmentsTx(ctx context.Context, tx *sql.Tx, taskID, messageID string, ids []string) ([]domain.Attachment, error) {
	return s.bindTaskMessageAttachmentsTx(ctx, tx, taskID, messageID, ids, nil, time.Time{})
}

func (s *Store) bindTaskMessageAttachmentsTx(ctx context.Context, tx *sql.Tx, taskID, messageID string, ids []string, source *TaskMessageAttachmentSource, now time.Time) ([]domain.Attachment, error) {
	items, err := s.resolveMessageAttachments(ctx, tx, taskID, ids, source)
	if err != nil {
		return nil, err
	}
	for i, item := range items {
		item.MessageID = messageID
		if item.TaskID == taskID {
			if _, err := tx.ExecContext(ctx, `UPDATE attachments SET message_id=? WHERE id=? AND task_id=? AND message_id=''`, messageID, item.ID, taskID); err != nil {
				return nil, err
			}
		} else {
			// Blobs are immutable and addressed by hash. The target owns a new
			// attachment row and shares the durable blob with the source row.
			sourceID := item.ID
			item.ID, item.TaskID, item.CreatedAt = domain.NewID("attachment"), taskID, now
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO attachments(id,task_id,message_id,name,media_type,size_bytes,sha256,created_at)
				VALUES(?,?,?,?,?,?,?,?)`, item.ID, taskID, messageID, item.Name, item.MediaType, item.Size, item.SHA256, timeString(now)); err != nil {
				return nil, err
			}
			if err := appendAudit(ctx, tx, source.Actor, "attachment.transfer", "attachment", item.ID, map[string]any{
				"source_task_id": source.TaskID, "target_task_id": taskID,
				"source_attachment_id": sourceID, "message_id": messageID, "size": item.Size,
			}, timeString(now)); err != nil {
				return nil, err
			}
		}
		items[i] = item
	}
	return items, nil
}

func (s *Store) DeleteDraftAttachment(ctx context.Context, taskID, id string) error {
	item, err := s.Attachment(ctx, taskID, id)
	if err != nil {
		return err
	}
	if item.MessageID != "" {
		return fmt.Errorf("sent attachment cannot be deleted")
	}
	var referenced bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM build_artifacts WHERE attachment_id=?)`, id).Scan(&referenced); err != nil {
		return err
	}
	if referenced {
		return ErrAttachmentInUse
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM attachments WHERE id=? AND task_id=? AND message_id=''`, id, taskID)
	if err != nil {
		if isForeignKeyConstraintError(err) {
			return ErrAttachmentInUse
		}
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return sql.ErrNoRows
	}
	s.removeOrphanedAttachmentBlobs(ctx, []string{item.SHA256})
	return nil
}
