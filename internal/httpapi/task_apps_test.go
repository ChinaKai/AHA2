package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hostedapp"
	"github.com/coder/websocket"
)

type appSharedFixture struct {
	*appFixture
	gestures chan hostedapp.Gesture
}

func (f *appSharedFixture) ConnectTask(ctx context.Context, _ hostedapp.Instance) (hostedapp.Pipe, error) {
	a, b := net.Pipe()
	context.AfterFunc(ctx, func() { b.Close() })
	go func() {
		defer b.Close()
		var buf bytes.Buffer
		jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 1280, 800)), nil)
		b.Write([]byte("AHA-T1\n"))
		decoder := json.NewDecoder(b)
		for {
			var g hostedapp.Gesture
			if decoder.Decode(&g) != nil {
				return
			}
			if g.Type != "observe" {
				f.gestures <- g
			}
			b.Write([]byte{1})
			binary.Write(b, binary.BigEndian, uint32(buf.Len()))
			b.Write(buf.Bytes())
		}
	}()
	return a, nil
}

func TestHostedAppTaskMCP(t *testing.T) {
	fixture := &appSharedFixture{appFixture: &appFixture{input: make(chan appInput, 4)}, gestures: make(chan hostedapp.Gesture, 4)}
	exerciseSharedApp(t, fixture, fixture)
}

func exerciseSharedApp(t *testing.T, driver hostedapp.Runtime, fixture *appSharedFixture) {
	h := newCoreMCPHarness(t)
	service := New(Config{Store: h.database, App: h.service, Auth: auth.NewService(h.database, "setup-test", time.Hour), AgentCapabilities: h.caps})
	service.hostedApps = hostedapp.New(t.TempDir(), driver)
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	defer service.CloseAppViews()
	client := newCookieClient(t)
	proof := registerOwner(t, client, server.URL)
	owner, err := h.database.PrimaryOwnerID(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	task := createHardwareAPITask(t, h.database)
	other := createCoreTaskInProject(t, h, task, "workspace-write")
	var firstTurn domain.Turn
	issue := func(otherTask bool) string {
		current := task
		if otherTask {
			current = other
		}
		turn := createCoreTurn(t, h.database, current, "main", "batch-"+current.ID)
		if !otherTask {
			firstTurn = turn
		}
		return h.issue(current.ID, "main", turn.ID)
	}
	token, foreign := issue(false), issue(true)
	env := ""
	if driver == nil {
		env = service.hostedApps.Environments(h.ctx)[0].ID
	}
	a, err := service.hostedApps.CreateIn(h.ctx, owner, "Notes", "editor", env)
	if err != nil {
		t.Fatal(err)
	}
	b, err := service.hostedApps.CreateIn(h.ctx, owner, "Other", "editor", env)
	if err != nil {
		t.Fatal(err)
	}

	setShare := func(taskID, action, grant string) string {
		t.Helper()
		events, unsubscribe := h.service.Hub().Subscribe(taskID)
		defer unsubscribe()
		response := requestJSON(t, client, "POST", server.URL+"/api/v1/tasks/"+taskID+"/apps", map[string]string{"action": action, "id": a.ID, "grant": grant}, proof)
		var result struct {
			Instances []hostedapp.Shared `json:"instances"`
		}
		decodeResponse(t, response, &result)
		if response.StatusCode != 200 {
			t.Fatal("owner share", response.StatusCode)
		}
		select {
		case event := <-events:
			if event.Type != "app_grant_changed" || event.Sequence <= 0 || event.AggregateID != taskID {
				t.Fatal("unexpected app sharing event")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("missing app sharing event")
		}
		for _, item := range result.Instances {
			if item.ID == a.ID {
				return item.Grant
			}
		}
		t.Fatal("missing owner instance")
		return ""
	}
	share := func(action, grant string) string { return setShare(task.ID, action, grant) }
	mcp := server.URL + "/api/v1/agent/core/mcp"
	list := func(cred string, count int) {
		t.Helper()
		result := coreMCPCallTool(t, mcp, cred, "app_list", map[string]string{})
		var body struct {
			Instances []hostedapp.Shared `json:"instances"`
		}
		if result.IsError || result.Status != 200 || json.Unmarshal([]byte(result.Text), &body) != nil || len(body.Instances) != count || strings.Contains(result.Text, b.ID) {
			t.Fatal("list scope", result.Status)
		}
	}
	summary := func(id string, shared bool) {
		t.Helper()
		response := requestJSON(t, client, "GET", server.URL+"/api/v1/tasks/"+id+"/apps?summary=1", nil, proof)
		var result map[string]bool
		decodeResponse(t, response, &result)
		if value, ok := result["shared"]; response.StatusCode != 200 || !ok || value != shared || len(result) != 1 {
			t.Fatal("unexpected grant summary", response.StatusCode)
		}
	}
	summary(task.ID, false)
	list(token, 0)
	grant := share("share", "")
	summary(task.ID, true)
	summary(other.ID, false)
	list(token, 1)
	list(foreign, 0)
	q := map[string]any{"id": a.ID, "grant": grant}
	denied := func(cred, name string, args any) {
		t.Helper()
		result := coreMCPCallTool(t, mcp, cred, name, args)
		if !result.IsError || len(result.Content) > 1 {
			t.Fatal("unexpected access", name, result.Status)
		}
	}
	// A cursor beyond the history must not suppress an unnumbered live hint.
	streamCtx, stopStream := context.WithTimeout(t.Context(), 90*time.Second)
	defer stopStream()
	req, _ := http.NewRequestWithContext(streamCtx, "GET", server.URL+"/api/v1/tasks/"+task.ID+"/events?after=9999999", nil)
	stream, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	reader := bufio.NewScanner(stream.Body)
	global, stopGlobal := h.service.Hub().SubscribeAll()
	defer stopGlobal()
	peers, stopPeers := h.service.Hub().Subscribe(other.ID)
	defer stopPeers()
	local, stopLocal := h.service.Hub().Subscribe(task.ID)
	defer stopLocal()
	expectOpens := func(events <-chan domain.Event, want int) {
		t.Helper()
		count := 0
		for len(events) > 0 {
			if e := <-events; e.Type == "app_opened" {
				count++
			}
		}
		if count != want {
			t.Fatalf("got %d open notifications, want %d", count, want)
		}
	}
	readOpen := func() hostedapp.TaskOpen {
		t.Helper()
		expectOpens(local, 1)
		expectOpens(global, 0)
		expectOpens(peers, 0)
		for reader.Scan() {
			if strings.HasPrefix(reader.Text(), "id:") {
				t.Fatal("replayable id")
			}
			if reader.Text() != "event: app_opened" {
				continue
			}
			if !reader.Scan() {
				break
			}
			var hint struct {
				hostedapp.TaskOpen
				ID string `json:"id"`
			}
			// Reject any additional data such as a grant, session or frame.
			if !strictAppJSON([]byte(strings.TrimPrefix(reader.Text(), "data: ")), &hint) || hint.ID != a.ID || hint.TaskID != task.ID || !hint.Fresh() {
				t.Fatal("unexpected open payload")
			}
			return hint.TaskOpen
		}
		t.Fatal("no live open", reader.Err())
		return hostedapp.TaskOpen{}
	}
	denied(foreign, "app_open", q)
	denied(token, "app_open", map[string]any{"id": b.ID, "grant": grant})
	denied(token, "app_open", map[string]any{"id": a.ID, "grant": grant, "command": "invalid"})
	status, _, schemas := coreMCPToolsList(t, mcp, token)
	for _, tool := range appTools() {
		if status != 200 || schemas[tool.Name]["additionalProperties"] != false {
			t.Fatal("missing app tool", tool.Name)
		}
	}
	check := coreMCPCallTool(t, mcp, token, "app_status", q)
	if check.IsError || !strings.Contains(check.Text, `"running":false`) {
		t.Fatal("passive startup")
	}
	expectOpens(local, 0)
	expectOpens(peers, 0)
	cold := coreMCPCallTool(t, mcp, token, "app_open", q)
	var initial hostedapp.TaskResult
	if cold.IsError || json.Unmarshal([]byte(cold.Text), &initial) != nil || initial.Session == "" {
		t.Fatal("cold open failed")
	}
	firstOpen := readOpen()
	if r := coreMCPCallTool(t, mcp, foreign, "app_open", q); !r.IsError || strings.Contains(r.Text, "app_busy") || strings.Contains(r.Text, task.ID) {
		t.Fatal("holder disclosed without grant")
	}
	otherGrant := setShare(other.ID, "share", "")
	otherArgs := map[string]any{"id": a.ID, "grant": otherGrant}
	busy := func(name string, args any) {
		t.Helper()
		r := coreMCPCallTool(t, mcp, foreign, name, args)
		if !r.IsError || !strings.Contains(r.Text, "app_busy") || !strings.Contains(r.Text, task.ID) || len(r.Content) > 1 {
			t.Fatal("expected scoped busy", name)
		}
	}
	busy("app_open", otherArgs)
	// A valid grant in a different project permits knowing the app is busy,
	// but not the identity of a Task outside task_get scope.
	outside := createHardwareAPITask(t, h.database)
	outsideTurn := createCoreTurn(t, h.database, outside, "main", "batch-"+outside.ID)
	outsideToken := h.issue(outside.ID, "main", outsideTurn.ID)
	outsideGrant := setShare(outside.ID, "share", "")
	if r := coreMCPCallTool(t, mcp, outsideToken, "app_open", map[string]string{"id": a.ID, "grant": outsideGrant}); !r.IsError || !strings.Contains(r.Text, "app_busy") || strings.Contains(r.Text, task.ID) || len(r.Content) > 1 {
		t.Fatal("unexpected cross-project busy response")
	}
	busy("app_action", map[string]any{"id": a.ID, "grant": otherGrant, "session": "stale", "sequence": 1, "gesture": map[string]any{"type": "text", "text": "forbidden"}})
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, server.URL+"/api/v1/apps/"+a.ID+"/stream", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {server.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(4 << 20)
	send := func(args any) {
		t.Helper()
		data, _ := json.Marshal(args)
		if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
	}
	send(map[string]any{"id": a.ID, "csrf": proof, "follow": firstOpen})
	if typ, _, err := ws.Read(ctx); err != nil || typ != websocket.MessageBinary {
		t.Fatal("owner frame", err)
	}
	call := func(name string, args any) hostedapp.TaskResult {
		t.Helper()
		result := coreMCPCallTool(t, mcp, token, name, args)
		var body hostedapp.TaskResult
		if result.Status != 200 || result.IsError || json.Unmarshal([]byte(result.Text), &body) != nil {
			t.Fatalf("%s failed (%d) %s", name, result.Status, result.Text)
		}
		if name != "app_status" && name != "app_close" && (len(result.Content) != 2 || result.Content[1].MIMEType != "image/jpeg") {
			t.Fatal("missing image")
		}
		return body
	}
	expectOpens(local, 0)
	expectOpens(peers, 0)
	opened := call("app_open", q)
	if again := readOpen(); again.OpenedAt <= firstOpen.OpenedAt {
		t.Fatal("missing repeated open")
	}
	stream.Body.Close()
	if opened.Next != 1 || opened.Session != initial.Session {
		t.Fatal("session")
	}
	q["session"] = opened.Session
	call("app_observe", q)
	action := map[string]any{"id": a.ID, "grant": grant, "session": opened.Session, "sequence": 1, "gesture": map[string]any{"type": "text", "text": "Task AbC"}}
	call("app_action", action)
	denied(token, "app_action", action)
	send(map[string]any{"type": "text", "text": "Owner 甲"})
	if fixture != nil {
		if (<-fixture.gestures).Text != "Task AbC" || (<-fixture.input).Text != "Owner 甲" {
			t.Fatal("interleaving")
		}
	} else {
		time.Sleep(500 * time.Millisecond)
	}
	action["sequence"] = 2
	action["gesture"] = map[string]any{"type": "text", "text": "Task xyZ"}
	call("app_action", action)
	if fixture != nil {
		if (<-fixture.gestures).Text != "Task xyZ" || len(fixture.gestures) != 0 {
			t.Fatal("duplicate input")
		}
	}
	if call("app_status", map[string]string{"id": a.ID, "grant": grant}).Next != 3 {
		t.Fatal("sequence")
	}
	call("app_observe", q)
	expectOpens(local, 0)
	history, err := h.database.EventsAfter(h.ctx, "task", task.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range history {
		if e.Type == "app_opened" {
			t.Fatal("stored open in history")
		}
	}
	share("revoke", grant)
	summary(task.ID, false)
	otherOpen := func() string {
		t.Helper()
		r := coreMCPCallTool(t, mcp, foreign, "app_open", otherArgs)
		var session hostedapp.TaskResult
		if r.IsError || json.Unmarshal([]byte(r.Text), &session) != nil || session.Session == "" || session.Next != 1 {
			t.Fatal("second Task could not open")
		}
		return session.Session
	}
	second := otherOpen()
	action["sequence"] = 3
	denied(token, "app_action", action)
	denied(token, "app_observe", q)
	denied(token, "app_open", map[string]any{"id": a.ID, "grant": grant})
	send(map[string]any{"type": "text", "text": "Owner ok"})
	if fixture != nil && (<-fixture.input).Text != "Owner ok" {
		t.Fatal("owner revoked")
	}
	fresh := share("share", "")
	denied(token, "app_action", action)
	denied(token, "app_open", map[string]any{"id": a.ID, "grant": grant})
	if r := coreMCPCallTool(t, mcp, foreign, "app_close", map[string]any{"id": a.ID, "grant": otherGrant, "session": second}); r.IsError {
		t.Fatal("second close")
	}
	q = map[string]any{"id": a.ID, "grant": fresh}
	q["session"] = call("app_open", q).Session
	call("app_close", q)
	denied(token, "app_observe", q)
	list(token, 1)
	q = map[string]any{"id": a.ID, "grant": fresh}
	call("app_open", q)
	ws.CloseNow()
	busy("app_open", otherArgs)
	from := firstTurn.Status
	firstTurn.Status = domain.TurnFailed
	if err := h.database.UpdateTurn(h.ctx, firstTurn, from); err != nil {
		t.Fatal(err)
	}
	// No follow-up call by the failed Turn. The idle watcher must release it.
	time.Sleep(1500 * time.Millisecond)
	if otherOpen() == second {
		t.Fatal("reused stale session")
	}
	// Reconnecting from zero must not replay that open. The subscription
	// must also stop delivering new app hints after logout.
	replayCtx, stopReplay := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopReplay()
	replayReq, _ := http.NewRequestWithContext(replayCtx, "GET", server.URL+"/api/v1/tasks/"+other.ID+"/events", nil)
	replay, err := client.Do(replayReq)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Body.Close()
	if replay.StatusCode != 200 {
		t.Fatal("reconnect", replay.StatusCode)
	}
	logout := requestJSON(t, client, "POST", server.URL+"/api/v1/auth/logout", struct{}{}, proof)
	logout.Body.Close()
	otherOpen()
	scan := bufio.NewScanner(replay.Body)
	for scan.Scan() {
		if scan.Text() == "event: app_opened" {
			t.Fatal("replayed or delivered after logout")
		}
	}
	if scan.Err() != nil {
		t.Fatal(scan.Err())
	}
}
