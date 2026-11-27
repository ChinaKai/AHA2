package store

import (
	"context"
	"time"
)

type PetTaskMessage struct {
	ID   string    `json:"-"`
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Check the durable route as well as the sender. A channel participant named
// "pet" and messages from the task itself must not show as pet delegates.
const petTaskMessagePredicate = "route_kind='pet_delegate_message' AND from_agent_id='pet' AND kind='user_message'"

func (s *Store) LatestPetTaskMessages(ctx context.Context, ids []string) (map[string]PetTaskMessage, error) {
	result := make(map[string]PetTaskMessage, len(ids))
	for start := 0; start < len(ids); start += petDeskBatchSize {
		end := min(start+petDeskBatchSize, len(ids))
		args := make([]any, end-start)
		for index, id := range ids[start:end] {
			args[index] = id
		}
		err := s.latestPetTaskMessageBatch(ctx, args, result)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *Store) latestPetTaskMessageBatch(ctx context.Context, ids []any, result map[string]PetTaskMessage) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id,c.id,c.created_at,substr(c.summary,1,200)
		FROM tasks t JOIN conversation_items c ON c.sequence=(
			SELECT sequence FROM conversation_items WHERE task_id=t.id AND `+petTaskMessagePredicate+`
			ORDER BY sequence DESC LIMIT 1)
		WHERE t.id IN (`+placeholders(len(ids))+`)`, ids...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, at string
		var message PetTaskMessage
		if err := rows.Scan(&taskID, &message.ID, &at, &message.Text); err != nil {
			return err
		}
		message.At = parseTime(at)
		result[taskID] = message
	}
	return rows.Err()
}

// PetTaskMessages returns events in insertion order, ready to merge with
// other lifecycle events using their recorded timestamps.
func (s *Store) PetTaskMessages(ctx context.Context, taskID string) ([]PetTaskMessage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,created_at,substr(summary,1,200)
		FROM conversation_items WHERE task_id=? AND `+petTaskMessagePredicate+` ORDER BY sequence`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PetTaskMessage
	for rows.Next() {
		var at string
		var message PetTaskMessage
		if err := rows.Scan(&message.ID, &at, &message.Text); err != nil {
			return nil, err
		}
		message.At = parseTime(at)
		result = append(result, message)
	}
	return result, rows.Err()
}
