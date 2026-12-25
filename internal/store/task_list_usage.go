package store

import (
	"context"
	"database/sql"
	"maps"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Group the covering Turn projection in SQLite so a list request does not
// transfer and decode one usage object for every historical Turn. The only MAX
// in the group selects the snapshot and usage JSON from its latest sequence
// (sequences are unique per Task). Turns without a session remain separate so
// their per-Turn cache alias and reported total are applied before summing.
var taskListUsageSQL = `
	WITH task_ids AS (SELECT value FROM json_each(?)),
	sessions AS MATERIALIZED (
		SELECT id, task_id, backend, context_usage_json,
		       CASE WHEN backend NOT IN ('claude','dsh','agy') AND json_valid(context_usage_json)
		            THEN json_type(context_usage_json)='object' AND json(context_usage_json)<>'{}'
		            ELSE 0 END AS has_preferred_snapshot
		FROM backend_sessions WHERE task_id IN task_ids
	),
	turn_usage AS (
		SELECT t.task_id,t.backend_session_id,MAX(t.sequence) AS latest_sequence,
		       t.runtime_config_snapshot_id,t.usage_json,
		       ` + taskUsageSum("input_tokens") + `,
		       ` + taskUsageSum("output_tokens") + `,
		       ` + taskUsageSum("cached_input_tokens") + `,
		       ` + taskUsageSum("cache_read_input_tokens") + `,
		       ` + taskUsageSum("cache_creation_input_tokens") + `,
		       ` + taskUsageSum("total_tokens") + `
		FROM turns t INDEXED BY idx_turns_token_usage
		LEFT JOIN sessions b ON b.id=t.backend_session_id AND b.task_id=t.task_id AND t.backend_session_id<>'' AND b.has_preferred_snapshot=1
		WHERE t.task_id IN task_ids AND b.id IS NULL
		  AND EXISTS (SELECT 1 FROM turns d WHERE d.task_id=t.task_id AND d.sequence=t.sequence
		              AND d.status IN ('succeeded','failed','interrupted','blocked'))
		  AND CASE WHEN json_valid(t.usage_json) THEN json_type(t.usage_json)='object' AND json(t.usage_json)<>'{}' ELSE 0 END
		GROUP BY t.task_id,t.backend_session_id,CASE WHEN t.backend_session_id='' THEN t.sequence ELSE 0 END
	)
	SELECT u.task_id,COALESCE(b.backend,r.backend,''),COALESCE(b.context_usage_json,''),u.usage_json,
	       u.input_tokens,u.output_tokens,u.cached_input_tokens,u.cache_read_input_tokens,u.cache_creation_input_tokens,u.total_tokens
	FROM turn_usage u
	LEFT JOIN sessions b ON b.id=u.backend_session_id AND b.task_id=u.task_id AND u.backend_session_id<>''
	LEFT JOIN runtime_config_snapshots r ON r.id=u.runtime_config_snapshot_id AND b.id IS NULL
	UNION ALL
	SELECT b.task_id,b.backend,b.context_usage_json,'',0,0,0,0,0,0
	FROM sessions b
	WHERE NOT EXISTS(
		SELECT 1 FROM turn_usage u WHERE u.task_id=b.task_id AND u.backend_session_id=b.id AND b.id<>''
	)`

var taskListUsageFallbackSQL = strings.Replace(taskListUsageSQL, " INDEXED BY idx_turns_token_usage", "", 1)

func taskUsageSum(key string) string {
	path := "'$." + key + "'"
	// The JSON operator returns quoted strings and textual booleans, which
	// cast to zero. Only JSON numbers contribute to the sum.
	return `COALESCE(SUM(CAST(usage_json -> ` + path + ` AS REAL)),0) AS ` + key
}

// TaskListTokenTotals preserves the list's provider-specific accounting:
// Claude, agy and DSH sum Turn usage, while other backends prefer the provider's
// session snapshot and fall back to the latest Turn's usage.
func (s *Store) TaskListTokenTotals(ctx context.Context, taskIDs []string) (map[string]float64, error) {
	totals := make(map[string]float64, len(taskIDs))
	if len(taskIDs) == 0 {
		return totals, nil
	}
	tx, versions, release, err := s.usageReader(ctx, "list_usage", taskIDs)
	if err != nil {
		return nil, err
	}
	defer release()
	var missing []string
	for _, id := range taskIDs {
		if rev, ok := versions[id]; ok {
			if total, hit := s.usage.list.get(id, rev); hit {
				if total.present {
					totals[id] = total.value
				}
				continue
			}
		}
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return totals, nil
	}
	fresh, err := readTaskListTotals(ctx, tx, missing)
	if err != nil {
		return nil, err
	}
	for _, id := range missing {
		if rev, ok := versions[id]; ok {
			value, present := fresh[id]
			s.usage.list.put(id, rev, listTotal{value, present}, 4096)
		}
	}
	maps.Copy(totals, fresh)
	return totals, nil
}

func readTaskListTotals(ctx context.Context, tx *sql.Tx, taskIDs []string) (map[string]float64, error) {
	totals := make(map[string]float64, len(taskIDs))
	rows, err := queryWithIndexFallback(ctx, tx, taskListUsageSQL, taskListUsageFallbackSQL, encodeJSON(taskIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, backend, snapshot, latest string
		var counters domain.TokenUsage
		if err := rows.Scan(&taskID, &backend, &snapshot, &latest, &counters.Input, &counters.Output,
			&counters.CachedInput, &counters.CacheRead, &counters.CacheWrite, &counters.ReportedTotal); err != nil {
			return nil, err
		}
		switch backend {
		case "dsh":
			// DSH list totals count each reported delta, including across model
			// changes. The context snapshot is a different metric.
		case "claude", "agy":
			if counters.Total(backend) == 0 {
				counters = domain.ReadTokenUsage(decodeJSON(snapshot, map[string]any{}))
			}
		default:
			usage := decodeJSON(snapshot, map[string]any{})
			if len(usage) == 0 {
				usage = decodeJSON(latest, map[string]any{})
			}
			counters = domain.ReadTokenUsage(usage)
		}
		totals[taskID] += counters.Total(backend)
	}
	return totals, rows.Err()
}
