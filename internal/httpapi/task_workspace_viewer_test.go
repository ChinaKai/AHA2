package httpapi

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspaceterminal"
)

func TestTaskWorkspaceViewerHTTP(t *testing.T) {
	fixture := newTaskDetailFixture(t, false)
	base := fixture.server.URL + "/api/v1/tasks/" + fixture.task.ID + "/workspace/"
	worktree := t.TempDir()
	if err := os.WriteFile(filepath.Join(worktree, "example.txt"), []byte("from task worktree"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.UpdateTaskWorkspace(t.Context(), fixture.task.ID, worktree, "", "", "", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		client       *http.Client
		status       int
		body         string
	}{
		{"GET", "state", http.DefaultClient, 401, "authentication_required"},
		{"GET", "state", fixture.client, 200, `"isGit":false`},
		{"GET", "state?availability=1", fixture.client, 200, `"available":true`},
		{"GET", "state?branch=HEAD%5E", fixture.client, 400, "workspace_viewer_invalid_branch"},
		{"GET", "state?branch=refs%2Fheads%2Fexample", fixture.client, 400, "workspace_viewer_not_git"},
		{"GET", "state?branch=refs%2Fheads%2Fexample&branch=", fixture.client, 400, "workspace_viewer_invalid_branch"},
		{"GET", "state?branch=%GG", fixture.client, 400, "workspace_viewer_invalid_path"},
		{"GET", "tree", fixture.client, 200, "example.txt"},
		{"GET", "file?path=example.txt", fixture.client, 200, "from task worktree"},
		{"HEAD", "file?path=example.txt", fixture.client, 200, ""},
		{"GET", "file?path=%2e%2e%2fexample.txt", fixture.client, 400, "workspace_viewer_invalid_path"},
		{"GET", "state?root=" + url.QueryEscape(worktree), fixture.client, 400, "workspace_viewer_invalid_path"},
		{"GET", "state?worktree=" + url.QueryEscape(worktree), fixture.client, 400, "workspace_viewer_invalid_worktree"},
		{"GET", "state?worktree=" + strings.Repeat("f", 64), fixture.client, 503, "workspace_viewer_git_failed"},
		{"GET", "state?worktree=", fixture.client, 400, "workspace_viewer_invalid_worktree"},
		{"GET", "tree?worktree=one&worktree=two", fixture.client, 400, "workspace_viewer_invalid_worktree"},
		{"GET", "state?repo=" + url.QueryEscape(worktree), fixture.client, 400, "workspace_viewer_invalid_repository"},
		{"GET", "tree?repo=ordinary", fixture.client, 400, "workspace_viewer_invalid_repository"},
		{"POST", "file?path=example.txt", fixture.client, 405, "method_not_allowed"},
		{"DELETE", "file?path=example.txt", fixture.client, 405, "method_not_allowed"},
		{"OPTIONS", "file", fixture.client, 405, "method_not_allowed"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, base+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := tc.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.status || !strings.Contains(string(body), tc.body) {
				t.Fatalf("HTTP %d, %s", response.StatusCode, body)
			}
			if tc.method == http.MethodHead && len(body) != 0 {
				t.Fatalf("HEAD returned a body: %s", body)
			}
			if response.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("cache policy: %s", response.Header.Get("Cache-Control"))
			}
		})
	}
	missing := filepath.Join(t.TempDir(), "removed-worktree")
	if err := fixture.database.UpdateTaskWorkspace(t.Context(), fixture.task.ID, missing, "", "", "", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	response := requestJSON(t, fixture.client, http.MethodGet, base+"state?availability=1", nil, "")
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("missing worktree: HTTP %d", response.StatusCode)
	}
}

func TestTaskWorkspaceViewerWorktreeListHTTP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Git fixture uses a POSIX script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is unavailable")
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), realGit, append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	fixture := newTaskDetailFixture(t, false)
	item, err := fixture.database.Workspace(t.Context(), fixture.task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(item.RootPath)
	if err != nil {
		t.Fatal(err)
	}
	runGit(root, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "readme.txt"), []byte("root\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(root, "add", ".")
	runGit(root, "commit", "-m", "root")
	head := runGit(root, "rev-parse", "HEAD")

	const outsideSlug = "task_0123456789abcdef"
	outside := filepath.Join(t.TempDir(), outsideSlug)
	runGit(root, "worktree", "add", "-b", "aha/"+outsideSlug, outside)
	if err := os.WriteFile(filepath.Join(outside, "readme.txt"), []byte("outside worktree\n"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "task_deadbeefdeadbeef")
	runGit(root, "worktree", "add", "-b", "aha/task_deadbeefdeadbeef", missing)
	if err := os.RemoveAll(missing); err != nil {
		t.Fatal(err)
	}
	strange := t.TempDir()

	gitBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(gitBin, "git"), []byte(`#!/bin/sh
case " $* " in
  *" worktree list --porcelain -z "*)
    [ "$AHA_TEST_VIEWER_FAILURE" = "list" ] && exit 1
    printf 'worktree %s\000HEAD %s\000branch refs/heads/main\000\000' "$AHA_TEST_VIEWER_MAIN" "$AHA_TEST_VIEWER_HEAD"
    printf 'worktree %s\000branch refs/heads/aha/%s\000\000' "$AHA_TEST_VIEWER_OUTSIDE" "$AHA_TEST_VIEWER_OUTSIDE_SLUG"
    printf 'worktree %s\000branch refs/heads/aha/task_deadbeefdeadbeef\000\000' "$AHA_TEST_VIEWER_MISSING"
    printf 'worktree %s\000branch refs/heads/strange\000\000' "$AHA_TEST_VIEWER_STRANGE"
    ;;
  *" rev-parse --path-format=absolute --git-common-dir "*)
    [ "$AHA_TEST_VIEWER_FAILURE" = "paths" ] && exit 1
    printf '%s\n' "$AHA_TEST_VIEWER_COMMON_DIR"
    ;;
  *) exec "$AHA_TEST_VIEWER_REAL_GIT" "$@" ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gitBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AHA_TEST_VIEWER_MAIN", root)
	t.Setenv("AHA_TEST_VIEWER_HEAD", head)
	t.Setenv("AHA_TEST_VIEWER_OUTSIDE", outside)
	t.Setenv("AHA_TEST_VIEWER_OUTSIDE_SLUG", outsideSlug)
	t.Setenv("AHA_TEST_VIEWER_MISSING", missing)
	t.Setenv("AHA_TEST_VIEWER_STRANGE", strange)
	t.Setenv("AHA_TEST_VIEWER_COMMON_DIR", filepath.Join(root, ".git"))
	t.Setenv("AHA_TEST_VIEWER_REAL_GIT", realGit)

	base := fixture.server.URL + "/api/v1/tasks/" + fixture.task.ID + "/workspace/"
	response := requestJSON(t, fixture.client, http.MethodGet, base+"state", nil, "")
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("state: HTTP %d %s (%v)", response.StatusCode, body, err)
	}
	for _, want := range []string{`"outsideRoot":true`, `"taskSlug":"` + outsideSlug + `"`, filepath.Base(missing), `"missing"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("state is missing %s: %s", want, body)
		}
	}
	if strings.Contains(string(body), strange) {
		t.Fatalf("state includes a path that is not a worktree: %s", body)
	}

	outsideID := fmt.Sprintf("%x", sha256.Sum256([]byte(outside)))
	missingID := fmt.Sprintf("%x", sha256.Sum256([]byte(missing)))
	strangeID := fmt.Sprintf("%x", sha256.Sum256([]byte(strange)))
	for _, tc := range []struct {
		name, failure, id string
		status            int
		code              string
	}{
		{"outside worktree", "", outsideID, 200, "outside worktree"},
		{"unknown ID", "", strings.Repeat("f", 64), 400, "workspace_viewer_invalid_worktree"},
		{"missing worktree", "", missingID, 404, "workspace_viewer_worktree_unavailable"},
		{"not a worktree", "", strangeID, 400, "workspace_viewer_invalid_worktree"},
		{"failed enumeration", "list", outsideID, 503, "workspace_viewer_git_failed"},
		{"failed validation", "paths", outsideID, 503, "workspace_viewer_git_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AHA_TEST_VIEWER_FAILURE", tc.failure)
			response := requestJSON(t, fixture.client, http.MethodGet, base+"file?path=readme.txt&worktree="+tc.id, nil, "")
			defer response.Body.Close()
			data, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != tc.status || !strings.Contains(string(data), tc.code) {
				t.Fatalf("HTTP %d %s (%v), want %d %s", response.StatusCode, data, err, tc.status, tc.code)
			}
		})
	}
}

func TestTaskWorkspaceViewerWorktreeProbeHTTP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Git probe fixture uses a POSIX script")
	}
	fixture := newTaskDetailFixture(t, false)
	item, err := fixture.database.Workspace(t.Context(), fixture.task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(item.RootPath)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "missing")
	gitBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(gitBin, "git"), []byte(`#!/bin/sh
case " $* " in
  *" worktree list --porcelain -z "*)
    [ "$AHA_TEST_VIEWER_FAILURE" = "list" ] && exit 1
    printf 'worktree %s\000\000' "$AHA_TEST_VIEWER_WORKTREE"
    ;;
  *" rev-parse --path-format=absolute --git-common-dir "*)
    [ "$AHA_TEST_VIEWER_FAILURE" = "paths" ] && exit 1
    printf '%s\n' "$AHA_TEST_VIEWER_COMMON_DIR"
    ;;
  *) exit 2 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gitBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AHA_TEST_VIEWER_WORKTREE", missing)
	t.Setenv("AHA_TEST_VIEWER_COMMON_DIR", filepath.Join(root, ".git"))
	known := fmt.Sprintf("%x", sha256.Sum256([]byte(missing)))
	base := fixture.server.URL + "/api/v1/tasks/" + fixture.task.ID + "/workspace/file?path=readme.txt&worktree="
	for _, tc := range []struct {
		name, failure, id string
		status            int
		code              string
	}{
		{"failed enumeration", "list", known, 503, "workspace_viewer_git_failed"},
		{"failed validation", "paths", known, 503, "workspace_viewer_git_failed"},
		{"unknown ID", "", strings.Repeat("f", 64), 400, "workspace_viewer_invalid_worktree"},
		{"missing checkout", "", known, 404, "workspace_viewer_worktree_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AHA_TEST_VIEWER_FAILURE", tc.failure)
			response := requestJSON(t, fixture.client, http.MethodGet, base+tc.id, nil, "")
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != tc.status || !strings.Contains(string(body), tc.code) {
				t.Fatalf("HTTP %d %s (%v), want %d %s", response.StatusCode, body, err, tc.status, tc.code)
			}
		})
	}
}

func TestWorkspaceViewerAndTerminalWithoutTaskHTTP(t *testing.T) {
	fixture := newTaskDetailFixture(t, false)
	ctx := t.Context()
	now := time.Now().UTC()
	project := domain.Project{ID: "project-without-tasks", Name: "Empty project", CreatedAt: now, UpdatedAt: now}
	if err := fixture.database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "example.txt"), []byte("from the workspace root"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []domain.Workspace{
		{ID: "empty", Name: "Empty workspace", Health: "ready"},
		{ID: "mirror", Name: "Remote mirror", Health: "ready", ReadOnly: true},
		{ID: "unhealthy", Name: "Unhealthy workspace", Health: "error"},
	} {
		ws.ProjectID, ws.RootPath = project.ID, root
		ws.Locality, ws.Transport = "local", "native"
		ws.CreatedAt, ws.UpdatedAt = now, now
		if err := fixture.database.CreateWorkspace(ctx, ws); err != nil {
			t.Fatal(err)
		}
	}
	base := fixture.server.URL + "/api/v1/workspaces/"
	check := func(client *http.Client, method, path string, wantStatus int, wantBody string) {
		t.Helper()
		response := requestJSON(t, client, method, base+path, nil, "")
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != wantStatus || !strings.Contains(string(body), wantBody) {
			t.Fatalf("%s %s: HTTP %d %s (%v)", method, path, response.StatusCode, body, err)
		}
	}
	check(http.DefaultClient, "GET", "empty/viewer/state", 401, "authentication_required")
	check(http.DefaultClient, "GET", "empty/workspace-terminal", 401, "authentication_required")
	check(fixture.client, "GET", "empty/viewer/state?availability=1", 200, `"available":true`)
	check(fixture.client, "GET", "empty/viewer/file?path=example.txt", 200, "from the workspace root")
	check(fixture.client, "GET", "empty/viewer/state?root="+url.QueryEscape(root), 400, "workspace_viewer_invalid_path")
	check(fixture.client, "POST", "empty/viewer/file?path=example.txt", 405, "method_not_allowed")
	check(fixture.client, "POST", "empty/workspace-terminal", 403, "csrf_rejected")
	check(fixture.client, "GET", "empty/workspace-terminal?workspace=mirror", 400, "workspace_terminal_invalid_target")
	for _, workspace := range []string{"mirror", "unhealthy", "missing"} {
		check(fixture.client, "GET", workspace+"/viewer/state", 404, "workspace_viewer_unavailable")
		check(fixture.client, "GET", workspace+"/workspace-terminal", 404, "workspace_terminal_unavailable")
	}
	if workspaceterminal.LocalSupported() {
		response := requestJSON(t, fixture.client, "GET", base+"empty/workspace-terminal", nil, "")
		var terminal struct{ Cwd string }
		decodeResponse(t, response, &terminal)
		if response.StatusCode != http.StatusOK || terminal.Cwd != root {
			t.Fatalf("workspace terminal: HTTP %d, cwd %q, want %q", response.StatusCode, terminal.Cwd, root)
		}
	}
}
