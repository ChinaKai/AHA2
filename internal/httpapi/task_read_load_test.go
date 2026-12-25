package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Opt in with AHA_TASK_READ_LOAD=1 or large (~5.5 GB). Use identical test sources on both
// revisions. Percentiles include auth, response transfer and JSON decoding.
func TestTaskReadLoad(t *testing.T) {
	size := os.Getenv("AHA_TASK_READ_LOAD")
	if size != "1" && size != "large" {
		t.Skip("large file-backed fixture")
	}
	hold := make(chan time.Duration, 1)
	entered := make(chan struct{}, 1)
	store.SetSQLQueryObserverForTest(func(q string) {
		if strings.Contains(q, "SELECT id FROM messages") && strings.Contains(q, "AND role='assistant'") {
			select {
			case delay := <-hold:
				entered <- struct{}{}
				time.Sleep(delay)
			default:
			}
		}
	})
	defer store.SetSQLQueryObserverForTest(nil)
	f := newTaskDetailFixture(t, false)
	ctx := t.Context()
	secondary, err := f.database.OpenSecondary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer secondary.Close()
	db, err := sql.Open("sqlite", filepath.Join(f.database.DataDir(), "aha2.db")+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	prompt := 16384
	if size == "large" {
		prompt = 655360
	}
	seedTaskReadHistory(t, db, f.task.ID, prompt)
	var tasks, countPet, countOther int
	if err := db.QueryRow("SELECT (SELECT COUNT(*) FROM tasks), (SELECT COUNT(*) FROM turns WHERE task_id='task_pet'),(SELECT COUNT(*) FROM turns WHERE task_id='sample-1')").Scan(&tasks, &countPet, &countOther); err != nil || tasks != 1013 || countPet != 8046 || countOther != 330 {
		t.Fatalf("unexpected fixture %d/%d/%d: %v", tasks, countPet, countOther, err)
	}
	var bytes int64
	if err := db.QueryRow("SELECT page_count*page_size FROM pragma_page_count,pragma_page_size").Scan(&bytes); err != nil {
		t.Fatal(err)
	}
	t.Log("database bytes", bytes)
	if bytes < int64(prompt)*8376 {
		t.Fatal("undersized fixture")
	}
	for _, id := range []string{"task_pet", "sample-1"} {
		start := time.Now()
		for range 10 {
			if _, err := f.database.TaskUsage(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		t.Log("usage mean", id, time.Since(start)/10)
	}
	paths := []string{"/api/v1/tasks/task_pet", "/api/v1/tasks/task_pet/agents/main/conversation?limit=20&categories=chat,update,error", "/api/v1/tasks?limit=50", "/api/v1/tasks/sample-1"}
	get := func(i int) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", f.server.URL+paths[i], nil)
		resp, err := f.client.Do(req)
		if err != nil {
			t.Errorf("GET %d: %v", i, err)
			return
		}
		defer resp.Body.Close()
		var body struct {
			OK           bool
			Task         domain.Task
			Tasks        []domain.Task
			Conversation domain.ConversationPage
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != 200 || !body.OK {
			t.Errorf("GET %d status=%d decode=%v", i, resp.StatusCode, err)
			return
		}
		switch i {
		case 0, 3:
			if body.Task.ID != strings.TrimPrefix(paths[i], "/api/v1/tasks/") || body.Task.TotalTokens != 120 {
				t.Errorf("detail %d tokens=%d", i, body.Task.TotalTokens)
			}
		case 1:
			if len(body.Conversation.Items) != 20 || body.Conversation.Items[19].TaskID != "task_pet" {
				t.Error("wrong page")
			}
		case 2:
			if len(body.Tasks) != 50 || body.Tasks[0].ID != "task_pet" || body.Tasks[0].TotalTokens != 120 {
				t.Error("wrong list")
			}
		}
	}
	for i := range paths {
		get(i)
	}
	for _, load := range []struct {
		name           string
		waves, clients int
		delay          time.Duration
	}{{"serial", 10, 1, 0}, {"mixed", 5, 4, 0}, {"held", 5, 4, 1200 * time.Millisecond}} {
		samples := make([][]time.Duration, len(paths))
		before := f.database.PoolStats()
		for wave := range load.waves {
			var wg sync.WaitGroup
			if load.clients > 1 {
				id := fmt.Sprintf("%s-%d", load.name, wave)
				now := time.Now().UTC()
				if _, err := f.database.AddConversationItem(ctx, domain.ConversationItem{ID: "new-" + id, TaskID: "task_pet", AgentID: "main", Category: "chat", Kind: "user_message", CreatedAt: now}); err != nil {
					t.Fatal(err)
				}
				hold <- load.delay
				turn := fmt.Sprintf("task_pet-%d", wave+1)
				if load.delay > 0 {
					turn = fmt.Sprintf("task_pet-%d", wave+6)
				}
				wg.Go(func() {
					_, err := f.database.FinalizeTurnReply(ctx, domain.Message{ID: "reply-" + id, TaskID: "task_pet", TurnID: turn, Role: "assistant", Sender: "main", Content: id, CreatedAt: now}, domain.ConversationItem{ID: "result-" + id, TaskID: "task_pet", TurnID: turn, AgentID: "main", Category: "chat", Kind: "agent_message", Summary: id, CreatedAt: now})
					if err != nil {
						t.Error(err)
					}
				})
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("transaction not entered")
				}
				wg.Go(func() {
					if turns, err := secondary.SyncTurnsPage(ctx, "task_pet", 0, 50); err != nil || len(turns) != 50 {
						t.Errorf("sync read %d: %v", len(turns), err)
					}
					if err := secondary.UpdateSyncState(ctx, domain.SyncState{Scope: "sample", Cursor: id}); err != nil {
						t.Error(err)
					}
				})
			}
			for i := range paths {
				offset := len(samples[i])
				samples[i] = append(samples[i], make([]time.Duration, load.clients)...)
				for j := range load.clients {
					run := func() { start := time.Now(); get(i); samples[i][offset+j] = time.Since(start) }
					if load.clients == 1 {
						run()
					} else {
						wg.Go(run)
					}
				}
			}
			wg.Wait()
			if load.clients > 1 {
				id := fmt.Sprintf("%s-%d", load.name, wave)
				st, err := secondary.SyncState(ctx, "sample")
				var count int
				if err != nil || st.Cursor != id || db.QueryRow("SELECT count(*) FROM messages WHERE role='assistant' AND content=?", id).Scan(&count) != nil || count != 1 {
					t.Fatal("missing write", id)
				}
			}
		}
		t.Log(load.name, "pool delta", f.database.PoolStats().WaitDuration-before.WaitDuration)
		for i, v := range samples {
			sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
			t.Logf("%s %d n=%d p50=%s p95=%s max=%s", load.name, i, len(v), v[(len(v)-1)/2], v[(len(v)*95-1)/100], v[len(v)-1])
		}
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM conversation_items WHERE task_id='task_pet' AND route_kind='turn_result'").Scan(&count); err != nil || count != 10 {
		t.Fatalf("final replies %d: %v", count, err)
	}
	var busy, pages, done int
	if err := db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &done); err != nil || busy != 0 || pages != done {
		t.Fatalf("checkpoint %d/%d/%d: %v", busy, pages, done, err)
	}
}

func seedTaskReadHistory(t *testing.T, db *sql.DB, source string, prompt int) {
	t.Helper()
	_, err := db.Exec(`
 WITH RECURSIVE n(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM n WHERE i<1011)
 INSERT INTO tasks(id,code,project_id,workspace_id,title,original_request,current_goal,status,runtime_config_snapshot_id,created_at,updated_at)
 SELECT CASE WHEN i=0 THEN 'task_pet' ELSE 'sample-'||i END,'sample-'||i,project_id,workspace_id,'History','','','active',runtime_config_snapshot_id,CASE WHEN i=0 THEN '2099-01-01T00:00:00Z' ELSE '2020-01-01T00:00:00Z' END,updated_at FROM n,tasks WHERE id=?;
 INSERT INTO task_agents(task_id,agent_id,role,status,title,runtime_config_snapshot_id,inherit_main,created_at,updated_at)
 SELECT id,'main','main','idle','',runtime_config_snapshot_id,0,'','' FROM tasks WHERE id IN ('task_pet','sample-1');
 INSERT INTO messages(id,task_id,role,sender,content,created_at) SELECT id,id,'user','owner','test','' FROM tasks WHERE id IN ('task_pet','sample-1');
 WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<8046)
 INSERT INTO task_rounds(id,task_id,sequence,input_message_id,status,created_at)
 SELECT id||'-'||i,id,i,id,'completed','' FROM tasks,n WHERE id='task_pet' OR (id='sample-1' AND i<=330);
 INSERT INTO turns(id,task_id,round_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at,backend_session_id,usage_json,prompt_snapshot)
 SELECT r.id,r.task_id,r.id,'main',sequence,r.task_id,'succeeded',runtime_config_snapshot_id,'',r.task_id,'{"input_tokens":100,"output_tokens":20,"cached_input_tokens":30,"model_active_ms":200,"tool_wait_ms":30}',printf('%.*c',?2,'a') FROM task_rounds r JOIN tasks t ON r.task_id=t.id;
 INSERT INTO backend_sessions(id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,status,context_usage_json,created_at,last_used_at)
 SELECT t.id,t.id,'main',t.workspace_id,'codex',r.model_id,1,'active','{"input_tokens":100,"output_tokens":20}','',''
 FROM tasks t JOIN runtime_config_snapshots r ON r.id=t.runtime_config_snapshot_id WHERE t.id IN ('task_pet','sample-1');
 WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<50000)
 INSERT INTO conversation_items(id,task_id,agent_id,stream_agent_id,category,kind,summary,payload_json,created_at)
 SELECT 'msg-'||i,'task_pet','main','main','chat','user_message','hello','{}','' FROM n;`, source, prompt)
	if err != nil {
		t.Fatal(err)
	}
}
