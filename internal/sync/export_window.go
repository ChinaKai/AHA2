package sync

import (
	"context"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	exportBatchSize    = 100
	exportObjectLimit  = 500
	exportHistoryLimit = 4000
	exportTimeLimit    = 10 * time.Second
	exportBatchPause   = 5 * time.Millisecond
)

var errExportWindowFull = errors.New("local sync export window full")

// ExportCursor resumes the bounded history scan during the lifetime of the
// sync runner. Durable applied/outbox keys make starting over safe.
type ExportCursor struct {
	device, scope string
	project, task string
	stage         int
	sequence      int64
}

type graphExportWindow struct {
	cursor    *ExportCursor
	remaining int
	flush     func() error
}

func (w *graphExportWindow) walkHistory(ctx context.Context, database *store.Store, device, project, task string, emitRound func(domain.TaskRound) error, emitTurn func(domain.Turn) error, emitConversation func(domain.ConversationItem) error) error {
	if err := walkHistoryPages(ctx, w, project, task, 0, func(after int64, limit int) ([]domain.TaskRound, error) {
		return database.SyncRoundsPage(ctx, task, after, limit)
	}, func(round domain.TaskRound) int64 { return int64(round.Sequence) }, emitHistoryPage(emitRound)); err != nil {
		return err
	}
	if err := walkHistoryPages(ctx, w, project, task, 1, func(after int64, limit int) ([]domain.Turn, error) {
		return database.SyncTurnsPage(ctx, task, after, limit)
	}, func(turn domain.Turn) int64 { return int64(turn.Sequence) }, emitHistoryPage(emitTurn)); err != nil {
		return err
	}
	// The cursor follows the identity page, even when every identity was
	// already applied or still in the outbox. Only new summaries are loaded.
	return walkHistoryPages(ctx, w, project, task, 2, func(after int64, limit int) ([]domain.ConversationItem, error) {
		return database.SyncConversationIdentityPage(ctx, task, after, limit)
	}, func(item domain.ConversationItem) int64 { return item.Sequence }, func(page []domain.ConversationItem) error {
		keys := make([]string, len(page))
		for i, item := range page {
			keys[i] = conversationObjectKey(device, item)
		}
		known, err := database.SyncAppliedOrQueuedKeys(ctx, keys)
		if err != nil {
			return err
		}
		var ids []string
		for i, item := range page {
			if _, ok := known[keys[i]]; !ok {
				ids = append(ids, item.ID)
			}
		}
		items, err := database.ConversationItemsByID(ctx, ids)
		if err != nil {
			return err
		}
		for _, item := range items {
			if err := emitConversation(item); err != nil {
				return err
			}
		}
		return nil
	})
}

func walkHistoryPages[T any](ctx context.Context, w *graphExportWindow, project, task string, stage int, read func(int64, int) ([]T, error), sequence func(T) int64, emit func([]T) error) error {
	var after int64 = -1
	cursor := w.cursor
	if cursor.project == project && cursor.task == task {
		if cursor.stage > stage {
			return nil
		}
		if cursor.stage == stage {
			after = cursor.sequence
		}
	}
	for w.remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		limit := min(exportBatchSize, w.remaining)
		page, err := read(after, limit)
		if err != nil || len(page) == 0 {
			return err
		}
		if err := emit(page); err != nil {
			return err
		}
		if err := w.flush(); err != nil {
			return err
		}
		after = sequence(page[len(page)-1])
		cursor.project, cursor.task, cursor.stage, cursor.sequence = project, task, stage, after
		w.remaining -= len(page)
		if len(page) < limit {
			return nil
		}
	}
	return errExportWindowFull
}

func emitHistoryPage[T any](emit func(T) error) func([]T) error {
	return func(page []T) error {
		for _, item := range page {
			if err := emit(item); err != nil {
				return err
			}
		}
		return nil
	}
}

func (r Runner) prepareLocalExport(parent context.Context, device string, save bool, objectLimit, historyLimit int, budget time.Duration) (Preview, error) {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	var preview Preview
	cursor := r.ExportCursor
	if cursor == nil || !save {
		cursor = &ExportCursor{}
	}
	if cursor.device != device || cursor.scope != r.scope() {
		*cursor = ExportCursor{device: device, scope: r.scope()}
	}
	var objects []domain.SyncObject
	flush := func() error {
		if len(objects) == 0 {
			return nil
		}
		keys := make([]string, len(objects))
		for i, object := range objects {
			keys[i] = object.IdempotencyKey
		}
		known, err := r.Store.SyncAppliedOrQueuedKeys(ctx, keys)
		if err != nil {
			return err
		}
		var pending []domain.SyncOutboxItem
		var upserts, deletes int
		var truncated bool
		for _, object := range objects {
			if _, ok := known[object.IdempotencyKey]; ok {
				continue
			}
			if preview.Upserts+preview.Deletes+len(pending) >= objectLimit {
				truncated = true
				break
			}
			known[object.IdempotencyKey] = struct{}{}
			pending = append(pending, domain.SyncOutboxItem{Scope: r.scope(), Object: object})
			if object.Operation == "delete" {
				deletes++
			} else {
				upserts++
			}
		}
		if save && len(pending) > 0 {
			if err := r.Store.EnqueueSyncBatch(ctx, pending); err != nil {
				return err
			}
		}
		preview.Upserts += upserts
		preview.Deletes += deletes
		objects = objects[:0]
		if truncated {
			return errExportWindowFull
		}
		return nil
	}
	yield := func() error {
		if err := flush(); err != nil {
			return err
		}
		timer := time.NewTimer(exportBatchPause)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	window := &graphExportWindow{cursor: cursor, remaining: historyLimit, flush: yield}
	err := walkBusinessObjects(ctx, r.Store, device, true, nil, window, func(object domain.SyncObject) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		objects = append(objects, object)
		if len(objects) == exportBatchSize {
			return yield()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	if parent.Err() != nil {
		return preview, parent.Err()
	}
	if errors.Is(err, errExportWindowFull) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		preview.LocalTruncated = true
		return preview, nil
	}
	if err == nil {
		*cursor = ExportCursor{device: device, scope: r.scope()}
	}
	return preview, err
}
