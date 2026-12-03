package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type viewerWorktreeProbeFixture struct {
	viewerFS
	listDelay, pathsDelay time.Duration
	listExit              int
	pathsErr              error
}

const viewerProbeCheckout = "/checkout"

func (source viewerWorktreeProbeFixture) git(ctx context.Context, _ int, _ bool, _ ...string) (viewerGitOutput, error) {
	select {
	case <-ctx.Done():
		return viewerGitOutput{}, ctx.Err()
	case <-time.After(source.listDelay):
		return viewerGitOutput{exit: source.listExit, data: []byte("worktree " + viewerProbeCheckout + "\x00\x00")}, nil
	}
}

func (source viewerWorktreeProbeFixture) checkWorktreePaths(ctx context.Context, _ string, _ []string) (viewerWorktreePaths, error) {
	select {
	case <-ctx.Done():
		return viewerWorktreePaths{}, ctx.Err()
	case <-time.After(source.pathsDelay):
		return viewerWorktreePaths{Current: viewerProbeCheckout, Status: []string{""}, Outside: []bool{false}}, source.pathsErr
	}
}

func TestWorkspaceViewerWorktreePathScope(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	dir := t.TempDir()
	runViewerFixtureGit(t, dir, "init", "-b", "main")
	writeViewerFixture(t, dir, "readme.txt", "one\n")
	runViewerFixtureGit(t, dir, "add", ".")
	runViewerFixtureGit(t, dir, "commit", "-m", "one")
	const slug = "task_0123456789abcdef"
	outside := filepath.Join(t.TempDir(), slug)
	runViewerFixtureGit(t, dir, "worktree", "add", "-b", "aha/"+slug, outside)

	unrelated := t.TempDir()
	runViewerFixtureGit(t, unrelated, "init", "-b", "main")
	writeViewerFixture(t, unrelated, "readme.txt", "unrelated\n")
	runViewerFixtureGit(t, unrelated, "add", ".")
	runViewerFixtureGit(t, unrelated, "commit", "-m", "unrelated")
	plain := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	traversal := outside + "/../" + filepath.Base(outside)

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	source := nativeViewerFS{root: root, dir: dir}
	dirs := []string{dir, outside, unrelated, plain, link, traversal}
	check, err := source.checkWorktreePaths(t.Context(), dir, dirs)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus := []string{"", "", "outside", "outside", "outside", "outside"}
	wantOutside := []bool{false, true, false, false, false, false}
	if !slices.Equal(check.Status, wantStatus) || !slices.Equal(check.Outside, wantOutside) {
		t.Fatalf("status %v, outside %v", check.Status, check.Outside)
	}
	for _, id := range []string{slug, "task_009_a3f81c", "task_1000_a3f81c"} {
		if got := viewerWorktreeTaskSlug("aha/"+id, "custom-dir"); got != id {
			t.Errorf("task slug from branch = %q, want %q", got, id)
		}
		if got := viewerWorktreeTaskSlug("custom-branch", id); got != id {
			t.Errorf("task slug from directory = %q, want %q", got, id)
		}
	}
	if got := viewerWorktreeTaskSlug("main", "topic"); got != "" {
		t.Fatalf("unexpected task slug: %q", got)
	}
	items := parseViewerWorktrees([]byte("worktree " + outside + "\x00branch refs/heads/aha/" + slug + "\x00\x00"))
	if len(items) != 1 || items[0].TaskSlug != slug {
		t.Fatalf("parsed worktree: %+v", items)
	}
}

func TestWorkspaceViewerSSHWorktreeRejections(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the SSH worker fixture requires a POSIX test host")
	}
	for _, name := range []string{"git", "sh", "python3"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s is unavailable", name)
		}
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	runViewerFixtureGit(t, dir, "init", "-b", "main")
	writeViewerFixture(t, dir, "readme.txt", "one\n")
	runViewerFixtureGit(t, dir, "add", ".")
	runViewerFixtureGit(t, dir, "commit", "-m", "one")
	head := runViewerFixtureGit(t, dir, "rev-parse", "HEAD")
	valid := filepath.Join(t.TempDir(), "task_0123456789abcdef")
	runViewerFixtureGit(t, dir, "worktree", "add", "-b", "aha/task_0123456789abcdef", valid)
	writeViewerFixture(t, valid, "readme.txt", "valid outside\n")
	unrelated := t.TempDir()
	runViewerFixtureGit(t, unrelated, "init", "-b", "main")
	writeViewerFixture(t, unrelated, "readme.txt", "unrelated\n")
	runViewerFixtureGit(t, unrelated, "add", ".")
	runViewerFixtureGit(t, unrelated, "commit", "-m", "unrelated")
	plain := t.TempDir()
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatal(err)
	}
	traversal := valid + "/../" + filepath.Base(valid)

	gitBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(gitBin, "git"), []byte(`#!/bin/sh
case " $* " in
  *" worktree list --porcelain -z "*)
    printf 'worktree %s\000HEAD %s\000branch refs/heads/main\000\000' "$AHA_TEST_VIEWER_MAIN" "$AHA_TEST_VIEWER_HEAD"
    printf 'worktree %s\000branch refs/heads/valid\000\000' "$AHA_TEST_VIEWER_VALID"
    printf 'worktree %s\000branch refs/heads/unrelated\000\000' "$AHA_TEST_VIEWER_UNRELATED"
    printf 'worktree %s\000branch refs/heads/plain\000\000' "$AHA_TEST_VIEWER_PLAIN"
    printf 'worktree %s\000branch refs/heads/linked\000\000' "$AHA_TEST_VIEWER_LINK"
    printf 'worktree %s\000branch refs/heads/traversal\000\000' "$AHA_TEST_VIEWER_TRAVERSAL"
    ;;
  *" rev-parse --path-format=absolute --git-common-dir "*)
    printf '%s\n' "$AHA_TEST_VIEWER_COMMON_DIR"
    ;;
  *) exec "$AHA_TEST_VIEWER_REAL_GIT" "$@" ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gitBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AHA_TEST_VIEWER_MAIN", dir)
	t.Setenv("AHA_TEST_VIEWER_HEAD", head)
	t.Setenv("AHA_TEST_VIEWER_VALID", valid)
	t.Setenv("AHA_TEST_VIEWER_UNRELATED", unrelated)
	t.Setenv("AHA_TEST_VIEWER_PLAIN", plain)
	t.Setenv("AHA_TEST_VIEWER_LINK", link)
	t.Setenv("AHA_TEST_VIEWER_TRAVERSAL", traversal)
	t.Setenv("AHA_TEST_VIEWER_COMMON_DIR", filepath.Join(dir, ".git"))
	t.Setenv("AHA_TEST_VIEWER_REAL_GIT", realGit)

	source := remoteViewerFS{root: dir, runner: viewerSSHFixture(t)}
	// readWorkspaceView is the path the HTTP handler takes; ErrViewerWorktree
	// becomes 400 workspace_viewer_invalid_worktree.
	request := func(worktree string) error {
		value, err := readWorkspaceView(t.Context(), source, domain.Task{}, "fixture", "fixture", WorkspaceViewerRequest{
			View: "file", Path: "readme.txt", Worktree: viewerWorktreeID(filepath.ToSlash(worktree)), workspaceRoot: dir,
		})
		if err == nil && value != (viewerContent{Text: "valid outside\n"}) {
			t.Fatalf("SSH worktree %s read %+v", worktree, value)
		}
		return err
	}
	if err := request(valid); err != nil {
		t.Fatalf("valid outside worktree: %v", err)
	}
	for name, path := range map[string]string{
		"unrelated repository": unrelated, "plain directory": plain,
		"symlink escape": link, "dot-dot traversal": traversal,
	} {
		if err := request(path); !errors.Is(err, ErrViewerWorktree) {
			t.Fatalf("SSH %s: %v, want %v", name, err, ErrViewerWorktree)
		}
	}
}

func TestWorkspaceViewerWorktreeProbes(t *testing.T) {
	transport := fmt.Errorf("worker connection failed: %w", ErrViewerTransport)
	for _, tc := range []struct {
		name   string
		source viewerWorktreeProbeFixture
		want   error
	}{
		{"git list fails", viewerWorktreeProbeFixture{listExit: 128}, ErrViewerGit},
		{"git list times out", viewerWorktreeProbeFixture{listDelay: 6 * time.Second}, ErrViewerGit},
		{"path validation fails", viewerWorktreeProbeFixture{pathsErr: ErrViewerGit}, ErrViewerGit},
		{"path validation transport fails", viewerWorktreeProbeFixture{pathsErr: transport}, transport},
		{"path validation times out", viewerWorktreeProbeFixture{pathsDelay: 6 * time.Second}, ErrViewerGit},
		{"stages have independent budgets", viewerWorktreeProbeFixture{listDelay: 4 * time.Second, pathsDelay: 4 * time.Second}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				req := WorkspaceViewerRequest{Worktree: viewerWorktreeID(viewerProbeCheckout)}
				items, _, _, err := selectViewerWorktree(t.Context(), tc.source, req)
				if err != tc.want || (tc.want == nil && len(items) != 1) {
					t.Fatalf("explicit worktree: got %d worktrees and %v, want %v", len(items), err, tc.want)
				}
				if tc.want != nil {
					items, _, _, err = selectViewerWorktree(t.Context(), tc.source, WorkspaceViewerRequest{})
					if err != nil || len(items) != 0 {
						t.Fatalf("default view: got %d worktrees and %v", len(items), err)
					}
				}
			})
		})
	}
}

func TestWorkspaceViewerWorktrees(t *testing.T) {
	testViewerGitSources(t, func(t *testing.T, dir string, source viewerFS) {
		submodule := t.TempDir()
		runViewerFixtureGit(t, submodule, "init", "-b", "sdk")
		writeViewerFixture(t, submodule, "readme.txt", "submodule contents\n")
		runViewerFixtureGit(t, submodule, "add", "readme.txt")
		runViewerFixtureGit(t, submodule, "commit", "-m", "SDK")
		subHead := runViewerFixtureGit(t, submodule, "rev-parse", "HEAD")
		const sdk = "modules/sdk"
		const mainOnly = "modules/main-only"

		runViewerFixtureGit(t, dir, "init", "-b", "main")
		writeViewerFixture(t, dir, ".git/info/exclude", "/.aha2-worktrees/\n")
		writeViewerFixture(t, dir, "readme.txt", "initial\n")
		runViewerFixtureGit(t, dir, "add", ".")
		runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+subHead+","+sdk)
		runViewerFixtureGit(t, dir, "commit", "-m", "initial")
		base := runViewerFixtureGit(t, dir, "rev-parse", "HEAD")
		taskDir := filepath.Join(t.TempDir(), "task")
		runViewerFixtureGit(t, dir, "worktree", "add", "-b", "task", taskDir)
		topic := filepath.Join(dir, ".aha2-worktrees", "topic")
		runViewerFixtureGit(t, dir, "worktree", "add", "-b", "topic", topic)
		writeViewerFixture(t, topic, "readme.txt", "topic commit\n")
		runViewerFixtureGit(t, topic, "commit", "-am", "topic commit")
		writeViewerFixture(t, dir, "readme.txt", "main commit\n")
		for _, rel := range []string{sdk, mainOnly} {
			runViewerFixtureGit(t, dir, "clone", submodule, rel)
		}
		runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+subHead+","+mainOnly)
		runViewerFixtureGit(t, dir, "commit", "-am", "main commit")
		head := runViewerFixtureGit(t, dir, "rev-parse", "HEAD")
		writeViewerFixture(t, dir, "readme.txt", "main edit\n")
		writeViewerFixture(t, dir, ".env", "hidden\n")
		writeViewerFixture(t, taskDir, "readme.txt", "task commit\n")
		runViewerFixtureGit(t, taskDir, "commit", "-am", "task commit")
		writeViewerFixture(t, taskDir, "task-only.txt", "task only\n")

		other := t.TempDir()
		outside := filepath.Join(other, "outside")
		missing := filepath.Join(dir, ".aha2-worktrees", "missing")
		unreadable := filepath.Join(dir, ".aha2-worktrees", "unreadable")
		replaced := filepath.Join(dir, ".aha2-worktrees", "replaced")
		for name, checkout := range map[string]string{
			"outside": outside, "missing": missing, "unreadable": unreadable, "replaced": replaced,
		} {
			runViewerFixtureGit(t, dir, "worktree", "add", "-b", name, checkout)
		}
		if err := os.MkdirAll(filepath.Join(outside, "keys"), 0700); err != nil {
			t.Fatal(err)
		}
		writeViewerFixture(t, outside, ".env", "outside secret\n")
		writeViewerFixture(t, outside, filepath.Join("keys", "id_rsa"), "outside key\n")
		if err := os.RemoveAll(missing); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(unreadable, ".git")); err != nil {
			t.Fatal(err)
		}
		runViewerFixtureGit(t, unreadable, "init", "-b", "unrelated")
		if err := os.Rename(replaced, filepath.Join(other, "moved")); err != nil {
			t.Fatal(err)
		}
		hasSymlink := os.Symlink(filepath.Join(other, "moved"), replaced) == nil

		switch original := source.(type) {
		case nativeViewerFS:
			handle, err := os.OpenRoot(taskDir)
			if err != nil {
				t.Fatal(err)
			}
			defer handle.Close()
			source = nativeViewerFS{root: handle, dir: taskDir}
		case remoteViewerFS:
			original.root = taskDir
			source = original
		}
		task := domain.Task{BaseCommit: base, TargetBranch: "main"}
		view := func(req WorkspaceViewerRequest) (any, error) {
			req.workspaceRoot, req.taskCheckout = dir, true
			return readWorkspaceView(t.Context(), source, task, "fixture", "fixture", req)
		}
		readState := func(worktree string) viewerState {
			t.Helper()
			value, err := view(WorkspaceViewerRequest{View: "state", Worktree: worktree})
			if err != nil {
				t.Fatal(err)
			}
			return value.(viewerState)
		}
		state := readState("")
		if state.Base != base || state.Branch != "task" || state.Ahead != 1 || state.Behind != 0 ||
			len(state.Worktrees) < 6 || !state.Worktrees[0].Main || state.Worktrees[0].Head != head[:7] {
			t.Fatalf("task state: %+v", state)
		}
		byName := map[string]viewerWorktree{}
		for _, item := range state.Worktrees {
			byName[item.Name] = item
		}
		if !byName["task"].Default || !byName["task"].Task || !byName["task"].OutsideRoot ||
			byName["missing"].Unavailable != "missing" || byName["unreadable"].Unavailable != "unreadable" ||
			!byName["outside"].OutsideRoot || byName["outside"].ID == "" || byName["outside"].Unavailable != "" ||
			(hasSymlink && byName["replaced"].ID != "") {
			t.Fatalf("worktrees: %+v", state.Worktrees)
		}
		metadata, err := json.Marshal(state.Worktrees)
		if err != nil || !strings.Contains(string(metadata), `"outsideRoot":true`) ||
			!strings.Contains(string(metadata), filepath.ToSlash(outside)) {
			t.Fatalf("worktree metadata: %s, %v", metadata, err)
		}
		for dir, text := range map[string]string{outside: "main commit\n", taskDir: "task commit\n"} {
			got, err := view(WorkspaceViewerRequest{View: "file", Path: "readme.txt", Worktree: viewerWorktreeID(filepath.ToSlash(dir))})
			if err != nil || got != (viewerContent{Text: text}) {
				t.Fatalf("outside worktree %s: %+v, %v", dir, got, err)
			}
		}
		outsideState := readState(byName["outside"].ID)
		if outsideState.Branch != "outside" || outsideState.Head != head ||
			outsideState.Ahead != 0 || outsideState.Behind != 0 {
			t.Fatalf("outside worktree state: %+v", outsideState)
		}
		outsideID := byName["outside"].ID
		for _, path := range []string{".env", "keys/id_rsa"} {
			got, err := view(WorkspaceViewerRequest{View: "file", Path: path, Worktree: outsideID})
			if err != nil || got != (viewerContent{Placeholder: "masked"}) {
				t.Fatalf("outside worktree file %s: %+v, %v", path, got, err)
			}
		}
		for _, test := range []struct{ path, entry string }{
			{"", ".env"}, {"keys", "keys/id_rsa"},
		} {
			value, err := view(WorkspaceViewerRequest{View: "tree", Path: test.path, Worktree: outsideID})
			if err != nil || !slices.ContainsFunc(value.(viewerTree).Entries, func(entry viewerEntry) bool {
				return entry.Path == test.entry && entry.Masked
			}) {
				t.Fatalf("outside worktree tree %q does not mask %s: %+v, %v", test.path, test.entry, value, err)
			}
		}
		if hasSymlink {
			if _, err := view(WorkspaceViewerRequest{View: "file", Path: "readme.txt", Worktree: viewerWorktreeID(filepath.ToSlash(replaced))}); !errors.Is(err, ErrViewerWorktree) {
				t.Fatalf("symlink-escaped worktree: %v", err)
			}
		}
		for _, name := range []string{"missing", "unreadable"} {
			if _, err := view(WorkspaceViewerRequest{View: "state", Worktree: byName[name].ID}); !errors.Is(err, ErrViewerWorktreeMissing) {
				t.Fatalf("%s worktree: %v", name, err)
			}
		}
		mainID := state.Worktrees[0].ID
		main := readState(mainID)
		if main.Base != "" || main.BaselineAvailable || main.Branch != "main" || main.Head != head ||
			main.Ahead != 0 || main.Behind != 0 || len(main.Commits) != 2 || len(main.Uncommitted) != 2 {
			t.Fatalf("main state: %+v", main)
		}
		for _, rel := range []string{sdk, mainOnly} {
			if !slices.ContainsFunc(main.Items, func(item viewerRepository) bool { return item.ID == rel && item.Readable }) {
				t.Fatalf("main worktree did not discover its initialized repository %s: %+v", rel, main.Items)
			}
			value, err := view(WorkspaceViewerRequest{View: "state", Worktree: mainID, Repo: rel})
			if err != nil {
				t.Fatal(err)
			}
			if sub := value.(viewerState); sub.Head != subHead || sub.Branch != "sdk" || !slices.Equal(sub.Worktrees, main.Worktrees) {
				t.Fatalf("explicit worktree + repo %s: %+v", rel, sub)
			}
		}
		value, err := view(WorkspaceViewerRequest{View: "state", Worktree: byName["topic"].ID, Repo: sdk, Branch: "refs/heads/sdk"})
		if err != nil {
			t.Fatal(err)
		}
		if unavailable := value.(viewerState); !unavailable.RepositoryUnavailable ||
			!slices.Equal(unavailable.Worktrees, main.Worktrees) ||
			!slices.ContainsFunc(unavailable.Items, func(item viewerRepository) bool { return item.ID == sdk && !item.Readable }) {
			t.Fatalf("uninitialized submodule should retain both selectors: %+v", unavailable)
		}
		if _, err := view(WorkspaceViewerRequest{View: "state", Worktree: byName["topic"].ID, Repo: mainOnly}); !errors.Is(err, ErrViewerRepository) {
			t.Fatalf("repo registered only on main should be unknown on topic: %v", err)
		}
		topicState := readState(byName["topic"].ID)
		if topicState.Base != "main" || topicState.Branch != "topic" || topicState.Ahead != 1 || topicState.Behind != 1 {
			t.Fatalf("topic state: %+v", topicState)
		}
		if again := readState(""); again.Base != base || again.Branch != "task" {
			t.Fatalf("restored task state: %+v", again)
		}
		for _, test := range []struct {
			req  WorkspaceViewerRequest
			text string
		}{
			{WorkspaceViewerRequest{View: "file", Path: "readme.txt"}, "main edit\n"},
			{WorkspaceViewerRequest{View: "diff", Scope: "uncommitted", Path: "readme.txt"}, "+main edit"},
		} {
			test.req.Worktree = mainID
			got, err := view(test.req)
			if err != nil || !strings.Contains(got.(viewerContent).Text, test.text) {
				t.Fatalf("%s: %+v, %v", test.req.View, got, err)
			}
		}
		tree, err := view(WorkspaceViewerRequest{View: "tree", Worktree: mainID})
		if err != nil || slices.ContainsFunc(tree.(viewerTree).Entries, func(entry viewerEntry) bool { return entry.Path == "task-only.txt" }) {
			t.Fatalf("main file tree: %+v, %v", tree, err)
		}
		got, err := view(WorkspaceViewerRequest{View: "file", Path: ".env", Worktree: mainID})
		if err != nil || got != (viewerContent{Placeholder: "masked"}) {
			t.Fatalf("masked file: %+v, %v", got, err)
		}
	})
}

func TestWorkspaceViewerCommitRanges(t *testing.T) {
	testViewerGitSources(t, func(t *testing.T, dir string, source viewerFS) {
		runViewerFixtureGit(t, dir, "init", "-b", "topic")
		for _, value := range []string{"one\n", "one\ntwo\n", "one\ntwo\nthree\n"} {
			writeViewerFixture(t, dir, "readme.txt", value)
			runViewerFixtureGit(t, dir, "add", ".")
			runViewerFixtureGit(t, dir, "commit", "-m", strings.TrimSpace(value))
		}
		base := runViewerFixtureGit(t, dir, "rev-parse", "HEAD^")
		head := runViewerFixtureGit(t, dir, "rev-parse", "HEAD")
		unrelated := runViewerFixtureGit(t, dir, "commit-tree", head+"^{tree}", "-m", "unrelated")
		for _, tc := range []struct {
			name, base  string
			filter      bool
			available   bool
			commitCount int
		}{
			{"full branch with a base", base, false, true, 3},
			{"after base", base, true, true, 1},
			{"base equals HEAD", head, true, true, 0},
			{"no base", "", true, false, 3},
			{"missing base object", strings.Repeat("f", 40), true, false, 3},
			{"unrelated base", unrelated, true, false, 3},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state, err := readViewerState(t.Context(), source, domain.Task{BaseCommit: tc.base},
					"fixture", WorkspaceViewerRequest{BaselineCommits: tc.filter}, viewerRepositories{})
				if err != nil || state.BaselineAvailable != tc.available || len(state.Commits) != tc.commitCount {
					t.Fatalf("range: %+v, %v", state, err)
				}
				if len(state.Commits) != 0 && (state.Commits[0].ID != head ||
					!slices.Equal(state.Commits[0].Files, []viewerChange{{Path: "readme.txt", Added: 1}})) {
					t.Fatalf("commit files: %+v", state.Commits[0])
				}
				if tc.base == base && (state.Ahead != 1 || state.Behind != 0 || len(state.BaseChanges) != 1) {
					t.Fatalf("range changed comparison: %+v", state)
				}
			})
		}
	})
}
