package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestProjectListPaginationAndSummaryAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	for _, id := range []string{"project-a", "project-b", "project-c"} {
		if err := database.CreateProject(ctx, domain.Project{
			ID: id, Name: id, Description: "description", ProjectType: "git",
			RepositoryIdentity: "repository/" + id, KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour)}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/projects?limit=2&view=summary", nil, "")
	var first map[string]any
	decodeResponse(t, response, &first)
	projects := first["projects"].([]any)
	if response.StatusCode != http.StatusOK || len(projects) != 2 || first["has_more"] != true || first["next_cursor"] == "" {
		t.Fatalf("first page status=%d response=%#v", response.StatusCode, first)
	}
	if _, found := projects[0].(map[string]any)["repository_identity"]; found {
		t.Fatalf("summary leaked repository identity: %#v", projects[0])
	}
	cursor := first["next_cursor"].(string)
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/projects?limit=2&cursor="+cursor, nil, "")
	var second map[string]any
	decodeResponse(t, response, &second)
	if len(second["projects"].([]any)) != 1 || second["has_more"] != false || second["next_cursor"] != "" {
		t.Fatalf("second page=%#v", second)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/projects", nil, "")
	var legacy map[string]any
	decodeResponse(t, response, &legacy)
	if _, found := legacy["has_more"]; found || len(legacy["projects"].([]any)) != 3 {
		t.Fatalf("legacy response changed: %#v", legacy)
	}
	if legacy["projects"].([]any)[0].(map[string]any)["repository_identity"] == "" {
		t.Fatalf("legacy detail fields missing: %#v", legacy)
	}
}

func TestProjectCountsAndTaskSearchBeyondFirstPage(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	old := createHardwareAPITask(t, database)
	old.Title = "Old Regression 你好"
	old.Status = domain.TaskActive
	if err := database.UpdateTaskTitle(ctx, old.ID, old.Title, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	current, err := database.Task(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != domain.TaskActive {
		if err := database.UpdateTaskStatus(ctx, old.ID, current.Status, domain.TaskActive, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 56 {
		newer := old
		newer.ID = domain.NewID("task")
		newer.Code = ""
		newer.Title = "New task " + strconv.Itoa(i)
		newer.Status = domain.TaskDraft
		newer.CreatedAt = old.CreatedAt.Add(time.Duration(i+1) * time.Second)
		if err := database.CreateTask(ctx, newer); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour)}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	registerOwner(t, client, server.URL)
	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/projects?limit=1&view=summary", nil, "")
	var projects struct {
		Projects        []projectSummary `json:"projects"`
		ActiveTaskCount int              `json:"active_task_count"`
	}
	decodeResponse(t, response, &projects)
	if response.StatusCode != http.StatusOK || len(projects.Projects) != 1 ||
		projects.Projects[0].TaskCount != 57 || projects.Projects[0].ActiveTaskCount != 1 || projects.ActiveTaskCount != 1 ||
		projects.Projects[0].LastTaskActiveAt == nil || projects.Projects[0].LastTaskActiveAt.IsZero() {
		t.Fatalf("project counts status=%d data=%+v", response.StatusCode, projects)
	}
	emptyProject := domain.Project{ID: domain.NewID("project"), Name: "No Tasks", CreatedAt: old.CreatedAt, UpdatedAt: old.CreatedAt}
	if err := database.CreateProject(ctx, emptyProject); err != nil {
		t.Fatal(err)
	}
	fullProjectsResp := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/projects", nil, "")
	var fullProjects struct {
		Projects []struct {
			ID               string     `json:"id"`
			LastTaskActiveAt *time.Time `json:"last_task_active_at"`
		} `json:"projects"`
	}
	decodeResponse(t, fullProjectsResp, &fullProjects)
	seenActive, seenEmpty := false, false
	for _, project := range fullProjects.Projects {
		if project.ID == old.ProjectID {
			seenActive = project.LastTaskActiveAt != nil && !project.LastTaskActiveAt.IsZero()
		}
		if project.ID == emptyProject.ID {
			seenEmpty = project.LastTaskActiveAt == nil
		}
	}
	if !seenActive || !seenEmpty {
		t.Fatalf("unexpected project last_task_active_at flags: seenActive=%t seenEmpty=%t projects=%+v", seenActive, seenEmpty, fullProjects.Projects)
	}
	for _, query := range []string{"hardware+REGRESSION", "hardware+" + current.Code, "%E4%BD%A0%E5%A5%BD"} {
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks?order=attention&limit=50&q="+query, nil, "")
		var results struct {
			Tasks []domain.Task `json:"tasks"`
		}
		decodeResponse(t, response, &results)
		if response.StatusCode != http.StatusOK || len(results.Tasks) != 1 || results.Tasks[0].ID != old.ID {
			t.Fatalf("search %s status=%d results=%d", query, response.StatusCode, len(results.Tasks))
		}
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks?order=attention&limit=1&q=hardware&search_status=active&search_project="+old.ProjectID+"&search_device=local", nil, "")
	var filteredPayload struct {
		Tasks   []domain.Task `json:"tasks"`
		HasMore bool          `json:"has_more"`
	}
	decodeResponse(t, response, &filteredPayload)
	if response.StatusCode != http.StatusOK || len(filteredPayload.Tasks) != 1 ||
		filteredPayload.Tasks[0].ID != old.ID || filteredPayload.HasMore {
		t.Fatalf("filtered search status=%d tasks=%d has_more=%t", response.StatusCode, len(filteredPayload.Tasks), filteredPayload.HasMore)
	}
	mirror := domain.Task{ID: "mirror-task", Code: current.Code, ReadOnly: true, OwnerDeviceID: "mirror-a", Status: domain.TaskCompleted}
	scope := taskSearchScope{Status: map[string]int{}}
	_, err = (&Server{store: database}).searchTasks(ctx, "", "task-1", map[string][]string{"search_status": {"draft"}}, []store.RemoteTaskMirror{{Task: mirror}}, &scope)
	if err != nil || len(scope.Hidden) != 2 || scope.Hidden[0].ReadOnly || !scope.Hidden[1].ReadOnly || scope.Hidden[1].OwnerDeviceID != mirror.OwnerDeviceID || scope.Hidden[1].ID != mirror.ID {
		t.Fatalf("mirror hits=%+v err=%v", scope.Hidden, err)
	}
	// Simulate deletion between the index scan and the full row read.
	filled, err := database.FillTaskSearchPage(ctx, []domain.Task{{ID: "deleted-id"}, mirror, {ID: old.ID}})
	if err != nil || len(filled) != 2 || filled[0].ID != mirror.ID || !filled[0].ReadOnly || filled[1].Title != old.Title {
		t.Fatalf("hydration after delete %+v err=%v", filled, err)
	}
	for _, tc := range []struct {
		suffix                  string
		matched, active, hidden int
	}{
		{"&search_status=draft", 56, 1, 0},
		{"&search_status=draft&q=task-1", 0, 1, 1},
		{"&search_status=draft&q=" + strings.ToUpper(current.Code), 0, 1, 1},
		{"&search_status=draft&q=" + current.Code + "&search_device=remote:other", 0, 0, 0},
		{"&search_status=draft&q=" + current.Code + "&search_project=" + emptyProject.ID, 0, 0, 0},
	} {
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks?order=attention&limit=1&scope=1"+tc.suffix, nil, "")
		var result struct {
			Tasks   []domain.Task
			HasMore bool `json:"has_more"`
			Scope   struct {
				Matched int
				Status  map[string]int
				Hidden  []struct{ ID string }
			}
		}
		decodeResponse(t, response, &result)
		if result.Scope.Matched != tc.matched || result.Scope.Status["active"] != tc.active || len(result.Scope.Hidden) != tc.hidden ||
			result.HasMore != (tc.matched > 1) || len(result.Tasks) != min(tc.matched, 1) || tc.hidden > 0 && result.Scope.Hidden[0].ID != old.ID {
			t.Errorf("task scope %s got %+v", tc.suffix, result.Scope)
		}
	}
}

func TestKnowledgePaginationIncludesGlobalNavigationContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC().Add(5 * time.Minute)
	for index, id := range []string{"global-recent-a", "global-recent-b"} {
		item := domain.KnowledgeEntry{
			ID: id, Scope: "global", ParentID: store.GlobalGeneralKnowledgeID, Slug: id,
			Type: "practice", Title: id, Body: "body", Status: domain.KnowledgeVerified,
			Confidence: 1, Revision: 1, CreatedAt: now.Add(time.Duration(index) * time.Minute),
			UpdatedAt: now.Add(time.Duration(index) * time.Minute), LastVerifiedAt: now,
		}
		if err := database.CreateKnowledge(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour)}).Handler())
	defer server.Close()
	client := newCookieClient(t)
	registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge?limit=1&summary=true", nil, "")
	var payload map[string]any
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload["has_more"] != true || payload["next_cursor"] == "" {
		t.Fatalf("knowledge page status=%d payload=%#v", response.StatusCode, payload)
	}
	entries := payload["knowledge"].([]any)
	byID := map[string]map[string]any{}
	for _, raw := range entries {
		item := raw.(map[string]any)
		byID[item["id"].(string)] = item
	}
	for _, id := range []string{
		store.GlobalKnowledgeRootID,
		store.GlobalGeneralKnowledgeID,
		store.GlobalAgentLessonsKnowledgeID,
		store.GlobalTechnicalLessonsKnowledgeID,
		store.GlobalBehaviorLessonsKnowledgeID,
		"global-recent-b",
	} {
		if byID[id] == nil {
			t.Fatalf("knowledge page omitted %s: %#v", id, byID)
		}
	}
	if body := strings.TrimSpace(byID[store.GlobalGeneralKnowledgeID]["body"].(string)); body == "" {
		t.Fatalf("global navigation summary omitted its description: %#v", byID[store.GlobalGeneralKnowledgeID])
	}
	if _, found := byID["global-recent-a"]; found {
		t.Fatalf("navigation context changed the one-item page boundary: %#v", byID)
	}
}

func TestPaginateByUpdatedUsesStableKeysetCursor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	items := []domain.Project{
		{ID: "project-b", UpdatedAt: now},
		{ID: "project-old", UpdatedAt: now.Add(-time.Minute)},
		{ID: "project-c", UpdatedAt: now},
		{ID: "project-new", UpdatedAt: now.Add(time.Minute)},
		{ID: "project-a", UpdatedAt: now},
	}
	options := listOptions{Paged: true, Limit: 2}
	first, err := paginateByUpdated(items, "projects", options, func(item domain.Project) (time.Time, string) {
		return item.UpdatedAt, item.ID
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := projectIDs(first.Items); !reflect.DeepEqual(got, []string{"project-new", "project-c"}) || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first page=%v has_more=%t cursor=%q", got, first.HasMore, first.NextCursor)
	}
	// A newer row inserted between requests must not shift the continuation or
	// duplicate an item from the first page.
	items = append(items, domain.Project{ID: "project-newer", UpdatedAt: now.Add(2 * time.Minute)})
	options.Cursor = first.NextCursor
	second, err := paginateByUpdated(items, "projects", options, func(item domain.Project) (time.Time, string) {
		return item.UpdatedAt, item.ID
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := projectIDs(second.Items); !reflect.DeepEqual(got, []string{"project-b", "project-a"}) || !second.HasMore {
		t.Fatalf("second page=%v has_more=%t", got, second.HasMore)
	}
	options.Cursor = second.NextCursor
	last, err := paginateByUpdated(items, "projects", options, func(item domain.Project) (time.Time, string) {
		return item.UpdatedAt, item.ID
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := projectIDs(last.Items); !reflect.DeepEqual(got, []string{"project-old"}) || last.HasMore || last.NextCursor != "" {
		t.Fatalf("last page=%v has_more=%t cursor=%q", got, last.HasMore, last.NextCursor)
	}
}

func TestListOptionsBoundariesAndCursorKinds(t *testing.T) {
	t.Parallel()
	for _, rawURL := range []string{
		"/api/v1/tasks?limit=0",
		"/api/v1/tasks?limit=201",
		"/api/v1/tasks?limit=2&page_size=3",
		"/api/v1/tasks?summary=maybe",
		"/api/v1/tasks?view=unknown",
	} {
		if _, err := parseListOptions(httptest.NewRequest("GET", rawURL, nil)); err == nil {
			t.Fatalf("invalid options accepted: %s", rawURL)
		}
	}
	options, err := parseListOptions(httptest.NewRequest("GET", "/api/v1/tasks?page_size=200&view=summary", nil))
	if err != nil || !options.Paged || !options.Summary || options.Limit != 200 {
		t.Fatalf("valid options=%#v err=%v", options, err)
	}
	cursor := encodeListCursor(listCursor{Kind: "projects", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano), ID: "project-a"})
	if _, err := paginateByUpdated([]domain.Task{}, "tasks", listOptions{Paged: true, Limit: 10, Cursor: cursor}, func(item domain.Task) (time.Time, string) {
		return item.UpdatedAt, item.ID
	}); err == nil {
		t.Fatal("cross-resource cursor was accepted")
	}
}

// TestPaginateTasksByAttentionMatchesStoreOrder covers the in-memory path used
// when remote mirrors are merged in: unfinished and failed Tasks come first even
// though every completed Task is newer, and the cursor crosses the group edge.
func TestPaginateTasksByAttentionMatchesStoreOrder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	items := []domain.Task{
		{ID: "done-new", Status: domain.TaskCompleted, CreatedAt: now.Add(3 * time.Minute)},
		{ID: "open-old", Status: domain.TaskActive, CreatedAt: now.Add(-time.Minute)},
		{ID: "done-old", Status: domain.TaskCompleted, CreatedAt: now.Add(time.Minute)},
		{ID: "failed-b", Status: domain.TaskFailed, CreatedAt: now},
		{ID: "blocked-a", Status: domain.TaskBlocked, CreatedAt: now},
	}
	options := listOptions{Paged: true, Limit: 2}
	var got []string
	for pageCount := 0; pageCount < 5; pageCount++ {
		page, err := paginateTasksByAttention(append([]domain.Task(nil), items...), options)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			got = append(got, item.ID)
		}
		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("last page kept a cursor: %q", page.NextCursor)
			}
			break
		}
		options.Cursor = page.NextCursor
	}
	if want := []string{"failed-b", "blocked-a", "open-old", "done-new", "done-old"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("attention order=%v want %v", got, want)
	}
	unpaged, err := paginateTasksByAttention(append([]domain.Task(nil), items...), listOptions{})
	if err != nil || len(unpaged.Items) != len(items) || unpaged.Items[0].ID != "failed-b" || unpaged.HasMore {
		t.Fatalf("unpaged attention list=%#v err=%v", unpaged, err)
	}
}

// TestTaskListOrderCursorsDoNotCrossOrders keeps the default creation-order
// cursor working as before and rejects a cursor continued under another order,
// which would otherwise skip or repeat Tasks silently.
func TestTaskListOrderCursorsDoNotCrossOrders(t *testing.T) {
	t.Parallel()
	for rawURL, want := range map[string]string{
		"/api/v1/tasks":                    "",
		"/api/v1/tasks?order=created":      "",
		"/api/v1/tasks?order=%20Attention": taskOrderAttention,
	} {
		order, err := parseTaskListOrder(httptest.NewRequest("GET", rawURL, nil))
		if err != nil || order != want {
			t.Fatalf("%s order=%q err=%v want %q", rawURL, order, err, want)
		}
	}
	if _, err := parseTaskListOrder(httptest.NewRequest("GET", "/api/v1/tasks?order=updated", nil)); err == nil {
		t.Fatal("unknown order accepted")
	}

	at := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	legacy := encodeListCursor(listCursor{Kind: "tasks", UpdatedAt: at, ID: "task-a"})
	created := encodeListCursor(listCursor{Kind: "tasks", At: at, ID: "task-a"})
	attention := taskAttentionCursor(domain.Task{ID: "task-a", Status: domain.TaskCompleted, CreatedAt: time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)})
	for _, cursor := range []string{legacy, created} {
		if _, _, err := listCursorPosition(listOptions{Paged: true, Limit: 10, Cursor: cursor}, "tasks"); err != nil {
			t.Fatalf("creation-order cursor rejected: %v", err)
		}
		if _, _, _, err := taskAttentionCursorPosition(listOptions{Paged: true, Limit: 10, Cursor: cursor}); err == nil {
			t.Fatal("creation-order cursor accepted by the attention order")
		}
	}
	if _, _, err := listCursorPosition(listOptions{Paged: true, Limit: 10, Cursor: attention}, "tasks"); err == nil {
		t.Fatal("attention cursor accepted by the creation order")
	}
	rank, position, id, err := taskAttentionCursorPosition(listOptions{Paged: true, Limit: 10, Cursor: attention})
	if err != nil || rank != 1 || id != "task-a" || position.Format(time.RFC3339Nano) != at {
		t.Fatalf("attention cursor rank=%d at=%s id=%s err=%v", rank, position, id, err)
	}
	badRank := encodeListCursor(listCursor{Kind: "tasks", Order: taskOrderAttention, Rank: 2, At: at, ID: "task-a"})
	if _, _, _, err := taskAttentionCursorPosition(listOptions{Paged: true, Limit: 10, Cursor: badRank}); err == nil {
		t.Fatal("out-of-range attention rank accepted")
	}
}

func TestSummaryViewsOmitHeavyDetailFields(t *testing.T) {
	t.Parallel()
	projectsJSON, err := json.Marshal(summarizeProjects([]domain.Project{{ID: "project-a", RepositoryIdentity: "large-repository-identity"}}, store.TaskFacetCounts{}))
	if err != nil {
		t.Fatal(err)
	}
	tasksJSON, err := json.Marshal(summarizeTasks([]domain.Task{{ID: "task-a", OriginalRequest: "large original request", SkillIDs: []string{"skill-a"}}}))
	if err != nil {
		t.Fatal(err)
	}
	knowledgeJSON, err := json.Marshal(summarizeKnowledge([]domain.KnowledgeEntry{{ID: "knowledge-a", Body: "large body", ContentHash: "hash"}}))
	if err != nil {
		t.Fatal(err)
	}
	for name, payload := range map[string]string{"projects": string(projectsJSON), "tasks": string(tasksJSON), "knowledge": string(knowledgeJSON)} {
		for _, forbidden := range []string{"large-repository-identity", "large original request", "skill-a", "large body", "\"content_hash\""} {
			if strings.Contains(payload, forbidden) {
				t.Fatalf("%s summary retained %q: %s", name, forbidden, payload)
			}
		}
	}
}

func projectIDs(items []domain.Project) []string {
	result := make([]string, 0, len(items))
	for _, item := range items {
		result = append(result, item.ID)
	}
	return result
}

func TestTaskWorkspaceScopeBeforeCountsAndPagination(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "workspace-scope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first := createHardwareAPITask(t, db)
	second := domain.Workspace{ID: "other", ProjectID: first.ProjectID, Name: "Local", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: first.CreatedAt, UpdatedAt: first.CreatedAt}
	if err := db.CreateWorkspace(ctx, second); err != nil {
		t.Fatal(err)
	}
	for i := range 55 {
		item := first
		item.ID, item.Code, item.Status = domain.NewID("task"), "", domain.TaskCompleted
		item.CreatedAt = first.CreatedAt.Add(time.Duration(i+1) * time.Second)
		if i < 2 {
			item.WorkspaceID, item.Status = second.ID, domain.TaskActive
		}
		if i == 2 {
			item.WorkspaceID = second.ID
		}
		if err := db.CreateTask(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour)}).Handler())
	defer server.Close()
	client := newCookieClient(t)
	registerOwner(t, client, server.URL)
	endpoint := server.URL + "/api/v1/tasks?order=attention&limit=1&summary=true&search_workspace=other&search_status=active&search_project=" + first.ProjectID
	var last string
	for i := 0; i < 2; i++ {
		var result struct {
			Tasks []taskSummary   `json:"tasks"`
			Scope taskSearchScope `json:"scope"`
			Next  string          `json:"next_cursor"`
		}
		decodeResponse(t, requestJSON(t, client, http.MethodGet, endpoint, nil, ""), &result)
		if result.Scope.Matched != 2 || result.Scope.Status["completed"] != 1 || result.Scope.Status["active"] != 2 || len(result.Tasks) != 1 || result.Tasks[0].WorkspaceID != "other" || result.Tasks[0].ID == last || (result.Next != "") != (i == 0) {
			t.Fatalf("page %d: %+v", i, result)
		}
		last = result.Tasks[0].ID
		endpoint += "&cursor=" + result.Next
	}
	var legacy struct {
		Tasks []domain.Task `json:"tasks"`
	}
	decodeResponse(t, requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks", nil, ""), &legacy)
	if len(legacy.Tasks) != 56 {
		t.Fatalf("legacy result count %d", len(legacy.Tasks))
	}
	mirror := domain.Task{ID: "remote", WorkspaceID: "remote-ws", OwnerDeviceID: "peer", ProjectID: first.ProjectID, ReadOnly: true, Status: domain.TaskCompleted}
	scope := taskSearchScope{Status: map[string]int{}}
	items, err := (&Server{store: db}).searchTasks(ctx, "", "", map[string][]string{"search_workspace": {"remote-ws"}}, []store.RemoteTaskMirror{{Task: mirror}}, &scope)
	if err != nil || scope.Matched != 1 || len(items) != 1 || !items[0].ReadOnly || items[0].ID != mirror.ID {
		t.Fatalf("mirror result %v %+v %v", items, scope, err)
	}
}
