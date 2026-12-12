package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const onboardingMirrorExists = `EXISTS(SELECT 1 FROM workspaces WHERE read_only=1)
	OR EXISTS(SELECT 1 FROM sync_remote_task_objects WHERE object_type='task')`

const onboardingTaskExists = `EXISTS(SELECT 1 FROM tasks
	WHERE id<>'task_pet' AND project_id<>'project_pet'
	AND NOT EXISTS(SELECT 1 FROM owner_assistants WHERE pet_task_id=tasks.id))`

func (s *Store) migrateOnboarding(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=159)`).Scan(&applied); err != nil || applied {
		return err
	}
	var hasDismissedAt bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('general_settings')
		WHERE name='onboarding_dismissed_at')`).Scan(&hasDismissedAt); err != nil {
		return err
	}
	if !hasDismissedAt {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE general_settings ADD COLUMN onboarding_dismissed_at TEXT`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO general_settings(id,language,updated_at)
		VALUES(1,'auto',strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	// Classify rows already present at upgrade. A model added during this
	// version's onboarding must leave the rest of the checklist visible.
	if _, err := tx.ExecContext(ctx, `
		UPDATE general_settings SET onboarding_dismissed_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE id=1 AND onboarding_dismissed_at IS NULL
		AND (EXISTS(SELECT 1 FROM projects WHERE project_type NOT IN ('system','channel'))
			OR EXISTS(SELECT 1 FROM models WHERE deleted_at='')
			OR `+onboardingTaskExists+` OR `+onboardingMirrorExists+`)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at)
		VALUES(159,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) OnboardingVisibility(ctx context.Context) (dismissedAt *time.Time, showAutomatically bool, err error) {
	var dismissed sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT onboarding_dismissed_at,
		NOT (`+onboardingMirrorExists+` OR `+onboardingTaskExists+`)
		FROM general_settings WHERE id=1`).Scan(&dismissed, &showAutomatically)
	if err == nil && dismissed.Valid {
		at := parseTime(dismissed.String)
		dismissedAt, showAutomatically = &at, false
	}
	return
}

func (s *Store) DismissOnboarding(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE general_settings
		SET onboarding_dismissed_at=COALESCE(onboarding_dismissed_at,?) WHERE id=1`, timeString(now))
	return err
}

// onboardingTaskOrder sorts Tasks by when they were really created.
// created_at is RFC3339Nano text, which drops trailing zeros: as text
// "...:00.001Z" sorts before "...:00Z" ('.' < 'Z'). julianday() reads both
// (to the millisecond); rowid, the insertion order, breaks ties.
const onboardingTaskOrder = `ORDER BY julianday(t.created_at),t.rowid`

// OnboardingTask returns the first template Task still present in a local
// Workspace. Its ID is an ordinary Task ID with a prefix for this entry point.
func (s *Store) OnboardingTask(ctx context.Context) (domain.Task, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT t.id FROM tasks t JOIN workspaces w ON w.id=t.workspace_id
		WHERE t.id GLOB 'task_starter_*' AND w.read_only=0 `+onboardingTaskOrder+` LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, nil
	}
	if err != nil {
		return domain.Task{}, err
	}
	return s.Task(ctx, id)
}

// ChannelCreateTaskID is the ID a channel "create_task" action gives the Task
// it creates. The channel service uses it; IsChannelTaskID recognizes it.
func ChannelCreateTaskID(actionID string) string {
	digest := sha256.Sum256([]byte(actionID))
	return "task_" + hex.EncodeToString(digest[:12])
}

// ChannelContinuationTaskID is the ID of the Task a channel conversation goes
// on in after its Task finished: one per finished Task and inbound message,
// so a redelivery finds the continuation it already made.
func ChannelContinuationTaskID(finishedTaskID, receiptID string) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{"channel-continuation", finishedTaskID, receiptID}, "\x00")))
	return "task_" + hex.EncodeToString(digest[:12])
}

// IsChannelTaskID reports whether id has the shape of a Task a channel
// created: "task_" and 24 hex digits, a digest of the "create_task" action
// (ChannelCreateTaskID, also used for accepted handoffs) or of the finished
// Task and inbound message a continuation follows. Every channel version used
// this shape, and nothing else in an ordinary project picks its own Task ID:
// NewTaskID gives task_<number>_<6 hex>, NewID 20 hex digits. Unlike routes,
// which the Owner can rebind and which go with a deleted Task, the ID stays.
func IsChannelTaskID(id string) bool {
	digest, ok := strings.CutPrefix(id, "task_")
	return ok && len(digest) == 24 && strings.Trim(digest, "0123456789abcdef") == ""
}

// OnboardingTasks reads the guide's first template Task (as OnboardingTask)
// and the owner's first Task however it was made: on the Tasks page or by the
// guide. Pet, system, channel-host and knowledge Tasks and read-only mirrors
// don't count as the owner's, and neither do Tasks a channel made in an
// ordinary project (a "create_task" action, an accepted handoff or a
// continuation), told apart by their ID and, in case, by the records naming
// them. Those records are read once into a set: a per-Task NOT EXISTS over
// channel_handoffs has no index to use and took seconds on a large library.
func (s *Store) OnboardingTasks(ctx context.Context) (template, first domain.Task, err error) {
	channelTasks := map[string]bool{}
	rows, err := s.db.QueryContext(ctx, `SELECT target_id FROM channel_pending_actions WHERE operation='create_task' AND target_id<>''
		UNION SELECT created_task_id FROM channel_handoffs WHERE created_task_id IS NOT NULL AND created_task_id<>''`)
	if err != nil {
		return template, first, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return template, first, err
		}
		channelTasks[id] = true
	}
	if err := rows.Close(); err != nil {
		return template, first, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT t.id FROM tasks t
		JOIN workspaces w ON w.id=t.workspace_id JOIN projects p ON p.id=t.project_id
		WHERE w.read_only=0 AND t.id<>'task_pet' AND t.project_id<>'project_pet'
		AND p.project_type NOT IN ('system','channel','knowledge')
		AND NOT EXISTS(SELECT 1 FROM owner_assistants WHERE pet_task_id=t.id)
		`+onboardingTaskOrder)
	if err != nil {
		return template, first, err
	}
	var templateID, firstID string
	for rows.Next() && (templateID == "" || firstID == "") {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return template, first, err
		}
		if channelTasks[id] || IsChannelTaskID(id) {
			continue
		}
		if firstID == "" {
			firstID = id
		}
		if templateID == "" && strings.HasPrefix(id, "task_starter_") {
			templateID = id
		}
	}
	if err := rows.Close(); err != nil {
		return template, first, err
	}
	if templateID != "" {
		if template, err = s.Task(ctx, templateID); err != nil {
			return template, first, err
		}
	}
	if firstID != "" {
		if first, err = s.Task(ctx, firstID); err != nil {
			return template, first, err
		}
	}
	return template, first, nil
}
