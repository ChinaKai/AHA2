package knowledgevault

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/store"
)

// SetHelpedStore connects the service's database to vault feedback. Standalone
// vault tools can still use the local feedback log without opening aha2.db.
func (m *Manager) SetHelpedStore(database *store.Store) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.helpedStore = database
	if m.enabled && VaultInitialized(m.config.VaultPath) {
		m.backfillHelpedLocked(context.Background())
	}
}

func (m *Manager) backfillHelpedLocked(ctx context.Context) {
	if m.helpedStore == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := m.backfillHelped(ctx); err != nil {
		log.Printf("knowledge vault helped backfill will retry on startup: %v", err)
	}
}

func (m *Manager) backfillHelped(ctx context.Context) error {
	done, err := m.helpedStore.VaultHelpedBackfilled(ctx)
	if err != nil || done {
		return err
	}
	// Read the historical file only until the database records completion.
	// A missing or empty file is a valid empty history. Leave a malformed
	// history retryable so a repaired file can still be imported.
	raw, err := os.ReadFile(m.agentStatePath())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var state agentWriteState
	if len(strings.TrimSpace(string(raw))) == 0 {
		log.Print("knowledge vault helped backfill: no feedback history found")
	} else if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	var votes []store.VaultHelpedFeedback
	for _, record := range state.Feedback {
		if record.Result.Kind != FeedbackHelped || record.Result.IdempotentReplay || strings.TrimSpace(record.Result.ID) == "" {
			continue
		}
		taskID := strings.TrimSpace(record.SourceTask)
		if taskID == "" {
			taskID = strings.TrimSpace(record.TaskID)
		}
		vote, err := helpedVote(record.Result, taskID, strings.TrimSpace(record.Key), record.At)
		if err != nil {
			return err
		}
		votes = append(votes, vote)
	}
	return m.helpedStore.BackfillVaultHelped(ctx, votes)
}

func helpedVote(result FeedbackResult, taskID, key, at string) (store.VaultHelpedFeedback, error) {
	vote := store.VaultHelpedFeedback{EntryID: strings.TrimSpace(result.ID), TaskID: taskID, Key: key, At: at}
	if key == "" {
		return vote, nil
	}
	var err error
	vote.Result, err = json.Marshal(result)
	return vote, err
}

func decodeHelpedReplay(raw []byte) (FeedbackResult, error) {
	var result FeedbackResult
	err := json.Unmarshal(raw, &result)
	result.IdempotentReplay = err == nil
	return result, err
}

func (m *Manager) recordHelpedLocked(ctx context.Context, request FeedbackRequest, result FeedbackResult, at time.Time) (FeedbackResult, error) {
	vote, err := helpedVote(result, request.SourceTask, request.IdempotencyKey, at.Format(time.RFC3339))
	if err != nil {
		return FeedbackResult{}, err
	}
	replay, err := m.helpedStore.RecordVaultHelped(ctx, vote)
	if err != nil {
		return FeedbackResult{}, err
	}
	if replay != nil {
		return decodeHelpedReplay(replay)
	}
	return result, nil
}
