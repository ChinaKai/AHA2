package store

import (
	"context"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Pair a narrow timing index with the existing token projection. The fields
// after prompt_snapshot otherwise require traversing every prompt's SQLite
// overflow pages on each live refresh. The unique task/sequence pair ties
// the two covering reads to the same turn.
const taskUsageTimingIndex = `CREATE INDEX IF NOT EXISTS idx_turns_usage_timing
 ON turns(task_id,sequence,status,agent_id,started_at,first_event_at,backend_finished_at)
 WHERE status IN ('succeeded','failed','interrupted','blocked')`

const taskUsageSQL = `
 WITH settled AS MATERIALIZED (
   SELECT t.id,d.agent_id,t.backend_session_id,t.usage_json,d.started_at,d.first_event_at,d.backend_finished_at,
          COALESCE(NULLIF(r.backend,''),b.backend,'') backend,
          COALESCE(NULLIF(r.model_id,''),b.model_id,'') model_id,r.wire_model
   FROM turns d INDEXED BY idx_turns_usage_timing
   JOIN turns t INDEXED BY idx_turns_token_usage ON t.task_id=d.task_id AND t.sequence=d.sequence
   LEFT JOIN runtime_config_snapshots r ON r.id=t.runtime_config_snapshot_id
   LEFT JOIN backend_sessions b ON b.task_id=t.task_id AND b.id=t.backend_session_id
   WHERE d.task_id=? AND d.status IN ('succeeded','failed','interrupted','blocked')
     AND CASE WHEN json_valid(t.usage_json) THEN json_type(t.usage_json)='object' AND json(t.usage_json)<>'{}' ELSE 0 END
 ), history AS (
   SELECT * FROM settled
   UNION ALL
   SELECT '',b.agent_id,b.id,b.context_usage_json,'','','',b.backend,b.model_id,NULL
   FROM backend_sessions b WHERE b.task_id=? AND b.backend<>'dsh'
     AND b.context_usage_json NOT IN ('','{}','null')
     AND NOT EXISTS(SELECT 1 FROM settled WHERE backend_session_id=b.id)
 )
 SELECT h.id,h.agent_id,h.usage_json,h.started_at,h.first_event_at,h.backend_finished_at,h.backend,h.model_id,
        COALESCE(NULLIF(m.display_name,''),NULLIF(h.wire_model,''),h.model_id),
        COALESCE(NULLIF(h.wire_model,''),m.wire_model,'')
 FROM history h LEFT JOIN models m ON m.id=h.model_id`

var taskUsageFallbackSQL = strings.NewReplacer(" INDEXED BY idx_turns_token_usage", "", " INDEXED BY idx_turns_usage_timing", "").Replace(taskUsageSQL)

// TaskUsage reads settled turns across all rounds and agents. A session can
// span model switches, so only use its metadata for missing snapshots.
func (s *Store) TaskUsage(ctx context.Context, taskID string) (domain.TaskUsageSummary, error) {
	rows, err := s.queryWithIndexFallback(ctx, taskUsageSQL, taskUsageFallbackSQL, taskID, taskID)
	if err != nil {
		return domain.TaskUsageSummary{}, err
	}
	defer rows.Close()
	var accumulator domain.TaskUsageAccumulator
	for rows.Next() {
		var turn domain.Turn
		var model domain.UsageModel
		var raw, start, first, end string
		if err := rows.Scan(&turn.ID, &turn.AgentID, &raw, &start, &first, &end, &model.Backend, &model.ModelID, &model.ModelName, &model.WireModel); err != nil {
			return domain.TaskUsageSummary{}, err
		}
		turn.Usage = decodeJSON(raw, map[string]any{})
		turn.StartedAt, turn.FirstEventAt, turn.BackendFinishedAt = parseTime(start), parseTime(first), parseTime(end)
		accumulator.Add(turn, model)
	}
	return accumulator.Summary(), rows.Err()
}
