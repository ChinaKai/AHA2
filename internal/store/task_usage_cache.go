package store

import (
	"cmp"
	"container/list"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// List and detail use different accounting. Keep only the final values, never
// the Turn stream, and don't let browsing long lists evict detail summaries.
type taskUsageCache struct {
	list   usageLRU[listTotal]
	detail usageLRU[domain.TaskUsageSummary]
	warn   sync.Once
}

type listTotal struct {
	value   float64
	present bool // No usage and reported zero are different map results.
}

type usageRevision struct {
	schema, generation, version int64
}

type usageEntry[T any] struct {
	id     string
	rev    usageRevision
	result T
}

type usageLRU[T any] struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

func (c *usageLRU[T]) get(id string, rev usageRevision) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[id]; e != nil {
		item := e.Value.(*usageEntry[T])
		if item.rev == rev {
			c.order.MoveToFront(e)
			return item.result, true
		}
	}
	var zero T
	return zero, false
}

// A slow read on an older WAL snapshot may finish last. Never replace a
// newer entry. Readers always check the exact revision, even after eviction.
func (c *usageLRU[T]) put(id string, rev usageRevision, result T, limit int) {
	if len(id) > 512 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	if e := c.entries[id]; e != nil {
		item := e.Value.(*usageEntry[T])
		if cmp.Or(cmp.Compare(item.rev.schema, rev.schema), cmp.Compare(item.rev.generation, rev.generation),
			cmp.Compare(item.rev.version, rev.version)) >= 0 {
			return
		}
		item.rev, item.result = rev, result
		c.order.MoveToFront(e)
		return
	}
	c.entries[id] = c.order.PushFront(&usageEntry[T]{id, rev, result})
	if c.order.Len() > limit {
		oldest := c.order.Back()
		delete(c.entries, c.order.Remove(oldest).(*usageEntry[T]).id)
	}
}

// A hand-edited schema missing an invalidation trigger must fall back to
// full reads. Include the schema cookie so repairing it also starts cold.
var usageVersionsSQL = func() string {
	names := make([]string, len(usageTriggers))
	for i, trigger := range usageTriggers {
		names[i] = "'" + strings.Fields(trigger)[0] + "'"
	}
	return `SELECT ids.value, (SELECT schema_version FROM pragma_schema_version),v.generation,
		v.revision + (SELECT revision FROM task_usage_versions WHERE scope='snapshots')
			+ CASE WHEN ? THEN (SELECT revision FROM task_usage_versions WHERE scope='models') ELSE 0 END,
		(SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND name IN (` + strings.Join(names, ",") + `))
		FROM json_each(?) ids CROSS JOIN task_usage_versions v ON v.scope='task:'||ids.value`
}()

// Check all keys in one query. The sum of the relevant counters
// only increases within a generation.
// Never cache a missing parent, including legacy orphan data.
func usageVersions(ctx context.Context, tx *sql.Tx, ids []string, stage string) (map[string]usageRevision, error) {
	rows, err := tx.QueryContext(ctx, usageVersionsSQL, stage == "usage", encodeJSON(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	revs := make(map[string]usageRevision, len(ids))
	for rows.Next() {
		var id string
		var rev usageRevision
		var triggers int
		if err := rows.Scan(&id, &rev.schema, &rev.generation, &rev.version, &triggers); err != nil {
			return nil, err
		}
		if triggers != len(usageTriggers) {
			return nil, fmt.Errorf("found %d of %d task usage triggers", triggers, len(usageTriggers))
		}
		revs[id] = rev
	}
	return revs, rows.Err()
}

// Pin the revision check and any cache misses to the same WAL snapshot.
// ReadOnly is essential: the writer's default BEGIN IMMEDIATE waits on writes.
func (s *Store) usageReader(ctx context.Context, stage string, ids []string) (*sql.Tx, map[string]usageRevision, func(), error) {
	conn, release, err := s.acquireReader(ctx, stage)
	if err != nil {
		return nil, nil, nil, err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		release()
		return nil, nil, nil, err
	}
	closeRead := func() { tx.Rollback(); release() }
	revs, err := usageVersions(ctx, tx, ids, stage)
	if err != nil {
		if ctx.Err() != nil {
			closeRead()
			return nil, nil, nil, ctx.Err()
		}
		s.usage.warn.Do(func() { slog.Warn("reading task usage without cache", "error", err) })
		revs = nil
	}
	return tx, revs, closeRead, nil
}

// Never share mutable group pointers with a response. Current throughput is
// added by the handler on each request and is never part of the stored result.
func cloneUsageSummary(s domain.TaskUsageSummary) domain.TaskUsageSummary {
	clone := func(groups []*domain.UsageGroup) []*domain.UsageGroup {
		out := make([]*domain.UsageGroup, len(groups))
		for i, group := range groups {
			g := *group
			if g.UsageModel != nil {
				m := *g.UsageModel
				g.UsageModel = &m
			}
			out[i] = &g
		}
		return out
	}
	s.ByModel, s.ByAgent = clone(s.ByModel), clone(s.ByAgent)
	return s
}

func cacheableUsageSummary(s domain.TaskUsageSummary) bool {
	if len(s.ByModel)+len(s.ByAgent) > 256 {
		return false
	}
	bytes := len(s.LongestTool)
	for _, g := range s.ByModel {
		bytes += len(g.Backend) + len(g.ModelID) + len(g.ModelName) + len(g.WireModel)
	}
	for _, g := range s.ByAgent {
		bytes += len(g.AgentID)
	}
	return bytes <= 64<<10
}
