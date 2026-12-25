package store

import (
	"context"
	"database/sql"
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

// Walk settled timings once, then seek the matching token row by the
// unique pair. Go already discards malformed and empty objects. Avoid
// parsing and serializing every JSON object in SQLite as well.
const taskUsageSQL = `
 WITH history AS (
   SELECT t.id,d.agent_id,t.backend_session_id,t.sequence,d.status,t.usage_json,d.started_at,d.first_event_at,d.backend_finished_at,
          COALESCE(NULLIF(b.backend,''),r.backend,'') backend,
          COALESCE(NULLIF(r.model_id,''),b.model_id,'') model_id,r.wire_model
   FROM turns d INDEXED BY idx_turns_usage_timing
   CROSS JOIN turns t INDEXED BY idx_turns_token_usage ON t.task_id=d.task_id AND t.sequence=d.sequence
   LEFT JOIN runtime_config_snapshots r ON r.id=t.runtime_config_snapshot_id
   LEFT JOIN backend_sessions b ON b.task_id=t.task_id AND b.id=t.backend_session_id
   WHERE d.task_id=? AND d.status IN ('succeeded','failed','interrupted','blocked')
     AND t.usage_json NOT IN ('','{}','null')
   UNION ALL
   SELECT '',b.agent_id,b.id,0,'',b.context_usage_json,'','','',b.backend,b.model_id,NULL
   FROM backend_sessions b WHERE b.task_id=? AND b.backend<>'dsh'
     AND b.context_usage_json NOT IN ('','{}','null')
 )
 SELECT h.id,h.agent_id,h.backend_session_id,h.status,h.usage_json,h.started_at,h.first_event_at,h.backend_finished_at,h.backend,h.model_id,
        COALESCE(NULLIF(m.display_name,''),NULLIF(h.wire_model,''),h.model_id),
        COALESCE(NULLIF(h.wire_model,''),m.wire_model,'')
 FROM history h LEFT JOIN models m ON m.id=h.model_id
 ORDER BY h.backend_session_id,h.id='',h.sequence`

var taskUsageFallbackSQL = strings.NewReplacer(" INDEXED BY idx_turns_token_usage", "", " INDEXED BY idx_turns_usage_timing", "").Replace(taskUsageSQL)

// Rows for each session arrive in sequence order, with its snapshot last.
// Retain only the latest billable turn and timing sums, even for long tasks.
type taskUsageSession struct {
	id       string
	observed domain.UsageObservations
	source   domain.Turn
	model    domain.UsageModel
}

func (s *taskUsageSession) flush(a *domain.TaskUsageAccumulator) {
	if s.source.Usage != nil {
		a.AddUsage(s.source, s.model, s.observed)
	}
}

func (s *taskUsageSession) record(a *domain.TaskUsageAccumulator, turn domain.Turn, model domain.UsageModel) {
	if s.id != turn.BackendSessionID {
		s.flush(a)
		*s = taskUsageSession{id: turn.BackendSessionID}
	}
	if len(turn.Usage) == 0 {
		return
	}
	if turn.ID != "" {
		if s.id == "" || domain.SessionSumsTurns(model.Backend) || model.Backend == "dsh" {
			// Each delta is attributed to its own frozen model, even on a
			// session that spans a DSH model switch.
			if domain.ReadTokenUsage(turn.Usage).Total(model.Backend) <= 0 {
				return
			}
			a.Add(turn, model)
			s.observed.TurnCount++
			return
		}
		if domain.ReadTokenUsage(turn.Usage).Total(model.Backend) > 0 {
			s.observed.Observe(turn)
		}
	} else {
		if domain.SessionSumsTurns(model.Backend) && s.observed.TurnCount > 0 {
			return
		}
		// A snapshot owns the agent and model. Keep the frozen wire name
		// when the last turn was for that same model.
		if s.source.ID != "" && s.model.ModelID == model.ModelID {
			model = s.model
		}
	}
	s.source, s.model = turn, model
}

// TaskUsage reads settled turns across all rounds and agents.
func (s *Store) TaskUsage(ctx context.Context, taskID string) (domain.TaskUsageSummary, error) {
	tx, versions, release, err := s.usageReader(ctx, "usage", []string{taskID})
	if err != nil {
		return domain.TaskUsageSummary{}, err
	}
	defer release()
	rev, ok := versions[taskID]
	if ok {
		if summary, hit := s.usage.detail.get(taskID, rev); hit {
			return cloneUsageSummary(summary), nil
		}
	}
	summary, err := readTaskUsage(ctx, tx, taskID)
	if err == nil && ok && cacheableUsageSummary(summary) {
		s.usage.detail.put(taskID, rev, cloneUsageSummary(summary), 128)
	}
	return summary, err
}

func readTaskUsage(ctx context.Context, tx *sql.Tx, taskID string) (domain.TaskUsageSummary, error) {
	rows, err := queryWithIndexFallback(ctx, tx, taskUsageSQL, taskUsageFallbackSQL, taskID, taskID)
	if err != nil {
		return domain.TaskUsageSummary{}, err
	}
	defer rows.Close()
	var accumulator domain.TaskUsageAccumulator
	var session taskUsageSession
	for rows.Next() {
		var turn domain.Turn
		var model domain.UsageModel
		var raw, start, first, end string
		if err := rows.Scan(&turn.ID, &turn.AgentID, &turn.BackendSessionID, &turn.Status, &raw, &start, &first, &end, &model.Backend, &model.ModelID, &model.ModelName, &model.WireModel); err != nil {
			return domain.TaskUsageSummary{}, err
		}
		turn.Usage = decodeJSON(raw, map[string]any{})
		turn.StartedAt, turn.FirstEventAt, turn.BackendFinishedAt = parseTime(start), parseTime(first), parseTime(end)
		session.record(&accumulator, turn, model)
	}
	session.flush(&accumulator)
	return accumulator.Summary(), rows.Err()
}
