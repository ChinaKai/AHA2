package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestWorkspaceViewerRepositories(t *testing.T) {
	testViewerGitSources(t, func(t *testing.T, dir string, source viewerFS) {
		const child = "modules/application"
		const nested = child + "/sdk"
		const deep = nested + "/tools"
		makeRepo := func(rel, branch, text string) {
			folder := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(folder, 0700); err != nil {
				t.Fatal(err)
			}
			runViewerFixtureGit(t, folder, "init", "-b", branch)
			writeViewerFixture(t, folder, "shared.txt", text+"\n")
			runViewerFixtureGit(t, folder, "add", "shared.txt")
			runViewerFixtureGit(t, folder, "commit", "-m", text)
		}
		makeRepo("", "main", "parent data")
		makeRepo(child, "feature", "child data")
		makeRepo(nested, "trunk", "nested data")
		makeRepo(deep, "main", "deep repository")
		makeRepo(child+"/unregistered", "main", "unregistered repository")
		childDir := filepath.Join(dir, filepath.FromSlash(child))
		nestedDir := filepath.Join(dir, filepath.FromSlash(nested))
		runViewerFixtureGit(t, nestedDir, "checkout", "--detach")
		childHead := runViewerFixtureGit(t, childDir, "rev-parse", "HEAD")
		nestedHead := runViewerFixtureGit(t, nestedDir, "rev-parse", "HEAD")
		deepHead := runViewerFixtureGit(t, filepath.Join(dir, filepath.FromSlash(deep)), "rev-parse", "HEAD")
		for _, link := range []struct{ parent, name, head string }{
			{nestedDir, "tools", deepHead},
			{childDir, "sdk", nestedHead},
		} {
			writeViewerFixture(t, link.parent, ".gitmodules", fmt.Sprintf("[submodule %q]\n path = %s\n url = ./unused\n", link.name, link.name))
			runViewerFixtureGit(t, link.parent, "add", ".gitmodules")
			runViewerFixtureGit(t, link.parent, "update-index", "--add", "--cacheinfo", "160000,"+link.head+","+link.name)
		}
		writeViewerFixture(t, dir, ".gitmodules", "[submodule \"application\"]\n path = "+child+"\n url = ./unused\n[submodule \"missing\"]\n path = modules/missing\n url = ./unused\n")
		runViewerFixtureGit(t, dir, "add", ".gitmodules")
		runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+childHead+","+child)
		runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+childHead+",modules/missing")
		runViewerFixtureGit(t, dir, "commit", "-m", "Add submodule pointers")
		runViewerFixtureGit(t, dir, "submodule", "absorbgitdirs", child)
		for _, rel := range []string{child, nested, deep} {
			marker, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel), ".git"))
			if err != nil || !marker.Mode().IsRegular() {
				t.Fatalf("expected an absorbed gitfile for %s: %v", rel, err)
			}
		}
		if err := os.MkdirAll(filepath.Join(dir, "modules/missing"), 0700); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		runViewerFixtureGit(t, outside, "init", "-b", "main")
		writeViewerFixture(t, outside, "shared.txt", "outside\n")
		runViewerFixtureGit(t, outside, "add", ".")
		runViewerFixtureGit(t, outside, "commit", "-m", "outside metadata")
		if err := os.Mkdir(filepath.Join(dir, "external"), 0700); err != nil {
			t.Fatal(err)
		}
		writeViewerFixture(t, dir, "external/.git", "gitdir: "+filepath.Join(outside, ".git")+"\n")
		outsideHead := runViewerFixtureGit(t, outside, "rev-parse", "HEAD")
		runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+outsideHead+",external")
		linkAllowed := os.Symlink(outside, filepath.Join(dir, "linked")) == nil
		if linkAllowed {
			// Even a registered Git link cannot select a symlink target.
			runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+childHead+",linked")
		}
		if err := os.Mkdir(filepath.Join(dir, "ordinary"), 0700); err != nil {
			t.Fatal(err)
		}
		writeViewerFixture(t, childDir, "shared.txt", "working change in child\n")
		writeViewerFixture(t, childDir, ".env", "hidden\n")
		writeViewerFixture(t, childDir, ".gitattributes", "shared.txt filter=sideeffect\n")
		runViewerFixtureGit(t, childDir, "add", ".gitattributes")
		runViewerFixtureGit(t, childDir, "config", "filter.sideeffect.clean", "echo run > callback-ran")
		runViewerFixtureGit(t, childDir, "config", "filter.sideeffect.required", "true")
		rootIndex := filepath.Join(dir, ".git", "index")
		childIndex := filepath.Join(dir, ".git", "modules", "application", "index")
		indexBefore := map[string]os.FileInfo{}
		for _, index := range []string{rootIndex, childIndex} {
			info, err := os.Stat(index)
			if err != nil {
				t.Fatal(err)
			}
			indexBefore[index] = info
		}

		task := domain.Task{Title: "task", TargetBranch: "main"}
		view := func(req WorkspaceViewerRequest) (any, error) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			return readWorkspaceView(ctx, source, task, "Workspace", "parent-repository", req)
		}
		read := func(req WorkspaceViewerRequest) any {
			t.Helper()
			value, err := view(req)
			if err != nil {
				t.Fatalf("%+v: %v", req, err)
			}
			return value
		}
		state := read(WorkspaceViewerRequest{View: "state"}).(viewerState)
		wantIDs := []string{"", "external", child, nested, deep, "modules/missing"}
		if linkAllowed {
			wantIDs = slices.Insert(wantIDs, 2, "linked")
		}
		ids := []string{}
		for _, item := range state.Items {
			ids = append(ids, item.ID)
			switch item.ID {
			case "":
				if item.Name != "parent-repository" || !item.Readable || item.Branch != "main" {
					t.Fatalf("root repository: %+v", item)
				}
			case child:
				if item.Name != "application" || item.Path != child || !item.Initialized || !item.Readable || item.Head != childHead || item.Branch != "feature" || item.Detached || !item.Dirty {
					t.Fatalf("submodule: %+v", item)
				}
			case nested:
				if !item.Readable || item.Branch != "" || !item.Detached || item.Head != nestedHead {
					t.Fatalf("nested repository: %+v", item)
				}
			case "modules/missing", "linked":
				if item.Initialized || item.Readable {
					t.Fatalf("unavailable repository: %+v", item)
				}
			case "external":
				if !item.Initialized || item.Readable || item.Head != "" || item.Dirty {
					t.Fatalf("external Git metadata: %+v", item)
				}
			}
		}
		if !slices.Equal(ids, wantIDs) || state.viewerRepositories.Truncated {
			t.Fatalf("repository list: %+v", state.viewerRepositories)
		}
		if got := read(WorkspaceViewerRequest{View: "state", Summary: true}).(viewerState); got.Version != state.Version {
			t.Fatalf("root summary version %s, full %s", got.Version, state.Version)
		}
		if _, err := os.Stat(filepath.Join(childDir, "callback-ran")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("submodule dirt probe ran a repository-configured filter: %v", err)
		}

		state = read(WorkspaceViewerRequest{View: "state", Repo: child, Base: "main"}).(viewerState)
		if !state.IsGit || state.Head != childHead || state.Base != "HEAD" || !state.BaseFallback || !state.BaseAtHead ||
			len(state.Commits) != 1 || state.Commits[0].ID != childHead ||
			!slices.ContainsFunc(state.Uncommitted, func(c viewerChange) bool { return c.Path == "shared.txt" }) {
			t.Fatalf("child state: %+v", state)
		}
		unavailable := read(WorkspaceViewerRequest{View: "state", Repo: "modules/missing"}).(viewerState)
		if !unavailable.RepositoryUnavailable || unavailable.IsGit || len(unavailable.Commits) != 0 || len(unavailable.Items) == 0 {
			t.Fatalf("unavailable state: %+v", unavailable)
		}

		list := read(WorkspaceViewerRequest{View: "tree", Repo: child}).(viewerTree)
		if !slices.ContainsFunc(list.Entries, func(e viewerEntry) bool { return e.Path == ".env" && e.Masked }) ||
			slices.ContainsFunc(list.Entries, func(e viewerEntry) bool { return e.Path == ".git" || strings.HasPrefix(e.Path, child) }) {
			t.Fatalf("child tree: %+v", list)
		}
		for repo, want := range map[string]string{"": "parent data\n", child: "working change in child\n", nested: "nested data\n", deep: "deep repository\n"} {
			if file := read(WorkspaceViewerRequest{View: "file", Repo: repo, Path: "shared.txt"}).(viewerContent); file.Text != want {
				t.Fatalf("file in %q: %+v", repo, file)
			}
		}
		diff := read(WorkspaceViewerRequest{View: "diff", Repo: child, Path: "shared.txt", Scope: "uncommitted"}).(viewerContent)
		if !strings.Contains(diff.Text, "-child data\n+working change in child\n") {
			t.Fatalf("child working diff: %+v", diff)
		}
		diff = read(WorkspaceViewerRequest{View: "diff", Repo: nested, Path: "shared.txt", Scope: "commit", Commit: nestedHead}).(viewerContent)
		if !strings.Contains(diff.Text, "+nested data\n") {
			t.Fatalf("nested commit diff: %+v", diff)
		}
		assertIndexUnchanged := func(index string) {
			t.Helper()
			after, err := os.Stat(index)
			before := indexBefore[index]
			if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("viewer modified index %q: %v", index, err)
			}
		}
		assertIndexUnchanged(childIndex)
		runViewerFixtureGit(t, childDir, "config", "--unset", "filter.sideeffect.required")
		runViewerFixtureGit(t, childDir, "config", "--unset", "filter.sideeffect.clean")
		runViewerFixtureGit(t, childDir, "branch", "main", childHead)
		runViewerFixtureGit(t, childDir, "add", "shared.txt")
		runViewerFixtureGit(t, childDir, "commit", "-m", "child change")
		state = read(WorkspaceViewerRequest{View: "state", Repo: child, Base: "parent-only", BaselineCommits: true}).(viewerState)
		if state.Base != "main" || !state.BaseFallback || state.BaseAtHead || state.Ahead != 1 || len(state.Commits) != 1 {
			t.Fatalf("child default branch fallback: %+v", state)
		}
		diff = read(WorkspaceViewerRequest{View: "diff", Repo: child, Base: "parent-only", Path: "shared.txt", Scope: "base"}).(viewerContent)
		if !strings.Contains(diff.Text, "-child data\n+working change in child\n") {
			t.Fatalf("child baseline diff: %+v", diff)
		}
		for _, tc := range []struct {
			req WorkspaceViewerRequest
			err error
		}{
			{WorkspaceViewerRequest{View: "state", Repo: "../outside"}, ErrViewerRepository},
			{WorkspaceViewerRequest{View: "tree", Repo: "ordinary"}, ErrViewerRepository},
			{WorkspaceViewerRequest{View: "file", Repo: child + "/unregistered", Path: "shared.txt"}, ErrViewerRepository},
			{WorkspaceViewerRequest{View: "file", Repo: "modules/missing", Path: "shared.txt"}, ErrViewerRepoMissing},
			{WorkspaceViewerRequest{View: "diff", Repo: "external", Path: "shared.txt", Scope: "commit", Commit: childHead}, ErrViewerRepoMissing},
			{WorkspaceViewerRequest{View: "file", Repo: child, Path: "../shared.txt"}, ErrViewerPath},
			{WorkspaceViewerRequest{View: "file", Repo: child, Path: ".git"}, ErrViewerPath},
			{WorkspaceViewerRequest{View: "file", Repo: child, Path: ".aha2-context/task.md"}, ErrViewerPath},
			{WorkspaceViewerRequest{View: "diff", Repo: child, Path: "shared.txt", Scope: "commit", Commit: nestedHead}, ErrViewerRevision},
		} {
			if _, err := view(tc.req); !errors.Is(err, tc.err) {
				t.Fatalf("%+v: got %v, want %v", tc.req, err, tc.err)
			}
		}
		if linkAllowed {
			if _, err := view(WorkspaceViewerRequest{View: "file", Repo: "linked", Path: "shared.txt"}); !errors.Is(err, ErrViewerRepoMissing) {
				t.Fatalf("symlink selection: %v", err)
			}
		}
		assertIndexUnchanged(rootIndex)
	})
}

func TestWorkspaceViewerLinkedWorktreeSubmodule(t *testing.T) {
	testViewerGitSources(t, func(t *testing.T, worktree string, source viewerFS) {
		isolateViewerGitConfig(t)
		const child = "libs/sub"
		const directoryChild = "application"
		submodule := t.TempDir()
		runViewerFixtureGit(t, submodule, "init", "-b", "main")
		writeViewerFixture(t, submodule, "source.txt", "original\n")
		runViewerFixtureGit(t, submodule, "add", "source.txt")
		runViewerFixtureGit(t, submodule, "commit", "-m", "Submodule source")
		head := runViewerFixtureGit(t, submodule, "rev-parse", "HEAD")

		main := t.TempDir()
		runViewerFixtureGit(t, main, "init", "-b", "main")
		runViewerFixtureGit(t, main, "-c", "protocol.file.allow=always", "submodule", "add", submodule, child)
		runViewerFixtureGit(t, main, "-c", "protocol.file.allow=always", "submodule", "add", submodule, directoryChild)
		writeViewerFixture(t, main, "parent.txt", "parent contents\n")
		runViewerFixtureGit(t, main, "add", "parent.txt")
		runViewerFixtureGit(t, main, "commit", "-m", "Add submodule")
		runViewerFixtureGit(t, main, "worktree", "add", "--detach", worktree, "HEAD")
		runViewerFixtureGit(t, worktree, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--", child)
		runViewerFixtureGit(t, worktree, "clone", submodule, directoryChild)
		directoryChildDir := filepath.Join(worktree, directoryChild)
		runViewerFixtureGit(t, directoryChildDir, "checkout", "-b", "application-feature")
		writeViewerFixture(t, directoryChildDir, "source.txt", "edited application source\n")
		runViewerFixtureGit(t, directoryChildDir, "add", "source.txt")
		childDir := filepath.Join(worktree, filepath.FromSlash(child))
		actualGitDir := runViewerFixtureGit(t, childDir, "rev-parse", "--absolute-git-dir")
		worktreeGitDir := runViewerFixtureGit(t, worktree, "rev-parse", "--absolute-git-dir")
		common := runViewerFixtureGit(t, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if !viewerModuleTarget(filepath.Join(worktreeGitDir, "modules"), actualGitDir) ||
			viewerModuleTarget(filepath.Join(common, "modules"), actualGitDir) {
			t.Fatalf("expected worktree-local submodule metadata: gitdir=%q, worktree gitdir=%q, common=%q", actualGitDir, worktreeGitDir, common)
		}
		switch fs := source.(type) {
		case nativeViewerFS:
			fs.gitDir = worktreeGitDir
			source = fs
		case remoteViewerFS:
			fs.root = main
			fs.checkout = &viewerRemoteWorktree{Dir: worktree, Common: common}
			source = fs
		}
		writeViewerFixture(t, childDir, "source.txt", "modified in worktree\n")

		read := func(req WorkspaceViewerRequest) any {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			req.workspaceRoot = main
			value, err := readWorkspaceView(ctx, source, domain.Task{}, "Linked worktree", "original-repository", req)
			if err != nil {
				t.Fatalf("%+v: %v", req, err)
			}
			return value
		}
		state := read(WorkspaceViewerRequest{View: "state"}).(viewerState)
		index := slices.IndexFunc(state.Items, func(repo viewerRepository) bool { return repo.ID == child })
		if index < 0 {
			t.Fatalf("submodule stayed out of the repository list: %+v", state.Items)
		}
		if repo := state.Items[index]; !repo.Initialized || !repo.Readable || !repo.Detached || repo.Head != head {
			t.Fatalf("linked worktree submodule: %+v (Git directory %s)", repo, actualGitDir)
		}
		t.Logf("%s initialized=true readable=true with metadata under the worktree Git directory", child)
		file := read(WorkspaceViewerRequest{View: "file", Repo: child, Path: "source.txt"}).(viewerContent)
		if file.Text != "modified in worktree\n" {
			t.Fatalf("submodule file: %+v", file)
		}
		diff := read(WorkspaceViewerRequest{View: "diff", Repo: child, Path: "source.txt", Scope: "uncommitted"}).(viewerContent)
		if !strings.Contains(diff.Text, "-original\n+modified in worktree\n") {
			t.Fatalf("submodule diff: %+v", diff)
		}
		t.Log("read the submodule file and its uncommitted diff")

		for _, sub := range []struct{ repo, branch, content string }{
			{child, "", "modified in worktree"},
			{directoryChild, "application-feature", "edited application source"},
		} {
			state := read(WorkspaceViewerRequest{View: "state", Repo: sub.repo}).(viewerState)
			if state.Head != head || state.Branch != sub.branch ||
				len(state.Commits) != 1 || state.Commits[0].Subject != "Submodule source" ||
				len(state.Uncommitted) != 1 || state.Uncommitted[0].Path != "source.txt" ||
				len(state.Worktrees) != 2 || !state.Worktrees[0].Main || !state.Worktrees[1].Default {
				t.Fatalf("submodule %s should keep outer worktrees and use its own status and history: %+v", sub.repo, state)
			}
			req := WorkspaceViewerRequest{View: "diff", Repo: sub.repo, Path: "source.txt", Scope: "uncommitted"}
			if diff := read(req).(viewerContent); !strings.Contains(diff.Text, "+"+sub.content+"\n") {
				t.Fatalf("linked worktree diff for %s: %+v", sub.repo, diff)
			}
			req.Worktree = state.Worktrees[0].ID
			if diff := read(req).(viewerContent); diff.Text != "" {
				t.Fatalf("switching worktrees should open the clean main copy of %s: %+v", sub.repo, diff)
			}
		}

		const ref = "refs/custom/topic"
		runViewerFixtureGit(t, childDir, "update-ref", ref, head)
		runViewerFixtureGit(t, childDir, "symbolic-ref", "HEAD", ref)
		state = read(WorkspaceViewerRequest{View: "state"}).(viewerState)
		index = slices.IndexFunc(state.Items, func(repo viewerRepository) bool { return repo.ID == child })
		if index < 0 || state.Items[index].Branch != ref || state.Items[index].Detached {
			t.Fatalf("symbolic HEAD outside refs/heads: %+v", state.Items)
		}
	})
}

func TestWorkspaceViewerDiscoversMoreThan64Repositories(t *testing.T) {
	testViewerGitSources(t, func(t *testing.T, dir string, source viewerFS) {
		runViewerFixtureGit(t, dir, "init", "-b", "main")
		writeViewerFixture(t, dir, "root.txt", "root\n")
		runViewerFixtureGit(t, dir, "add", ".")
		runViewerFixtureGit(t, dir, "commit", "-m", "root")
		head := runViewerFixtureGit(t, dir, "rev-parse", "HEAD")
		var links strings.Builder
		const linksCount = 70
		for i := 0; i < linksCount; i++ {
			fmt.Fprintf(&links, "160000 %s\tmodule-%02d\n", head, i)
		}
		cmd := exec.CommandContext(t.Context(), "git", "update-index", "--index-info")
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(links.String())
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Git link fixture: %v: %s", err, output)
		}
		repos, err := source.repositories(t.Context(), false)
		if err != nil || len(repos.Items) != linksCount+1 || repos.Truncated ||
			repos.Items[0].ID != "" || repos.Items[0].Name != filepath.Base(dir) || repos.Items[linksCount].ID != "module-69" {
			t.Fatalf("complete repository discovery: %+v, %v", repos, err)
		}
	})
}

func TestWorkspaceViewerGitlinkChanges(t *testing.T) {
	testViewerGitSources(t, func(t *testing.T, dir string, source viewerFS) {
		isolateViewerGitConfig(t)
		const child = "libs/child [module]"
		upstream := t.TempDir()
		runViewerFixtureGit(t, upstream, "init", "-b", "main")
		writeViewerFixture(t, upstream, "code.txt", "one\n")
		runViewerFixtureGit(t, upstream, "add", "code.txt")
		runViewerFixtureGit(t, upstream, "commit", "-m", "First child version")
		old := runViewerFixtureGit(t, upstream, "rev-parse", "HEAD")
		runViewerFixtureGit(t, dir, "init", "-b", "main")
		runViewerFixtureGit(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", upstream, child)
		runViewerFixtureGit(t, dir, "config", "submodule."+child+".ignore", "all")
		runViewerFixtureGit(t, dir, "config", "diff.submodule", "log")
		runViewerFixtureGit(t, dir, "commit", "-m", "Add child")
		parentBase := runViewerFixtureGit(t, dir, "rev-parse", "HEAD")
		childDir := filepath.Join(dir, filepath.FromSlash(child))
		writeViewerFixture(t, childDir, "code.txt", "two\n")
		runViewerFixtureGit(t, childDir, "add", "code.txt")
		runViewerFixtureGit(t, childDir, "commit", "-m", "Second child version")
		newHead := runViewerFixtureGit(t, childDir, "rev-parse", "HEAD")
		runViewerFixtureGit(t, dir, "add", "--force", "--", child)
		runViewerFixtureGit(t, dir, "commit", "-m", "Update only the child pointer")
		commit := runViewerFixtureGit(t, dir, "rev-parse", "HEAD")

		read := func(req WorkspaceViewerRequest) any {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			value, err := readWorkspaceView(ctx, source, domain.Task{BaseCommit: parentBase}, "Workspace", "parent-repository", req)
			if err != nil {
				t.Fatalf("%+v: %v", req, err)
			}
			return value
		}
		assertLink := func(changes []viewerChange, want viewerGitlink) {
			t.Helper()
			if len(changes) != 1 || changes[0].Path != child || changes[0].Gitlink == nil || *changes[0].Gitlink != want {
				t.Fatalf("gitlink changes: %+v, want %+v under %s", changes, want, child)
			}
		}
		assertPreview := func(scope, prior, next string) {
			t.Helper()
			diff := read(WorkspaceViewerRequest{View: "diff", Path: child, Scope: scope, Commit: commit}).(viewerContent)
			if !strings.Contains(diff.Text, "-Subproject commit "+prior) || !strings.Contains(diff.Text, "+Subproject commit "+next) ||
				strings.Contains(diff.Text, "code.txt") || strings.Contains(diff.Text, "Second child version") {
				t.Fatalf("%s pointer preview: %q", scope, diff.Text)
			}
		}
		state := read(WorkspaceViewerRequest{View: "state", BaselineCommits: true}).(viewerState)
		if len(state.Commits) != 1 {
			t.Fatalf("pointer-only commit: %+v", state.Commits)
		}
		for _, changes := range [][]viewerChange{state.Commits[0].Files, state.BaseChanges} {
			assertLink(changes, viewerGitlink{Old: old, New: newHead})
		}
		assertPreview("commit", old, newHead)
		assertPreview("base", old, newHead)
		comparison := WorkspaceViewerRequest{View: "diff", Repo: child, Scope: "pair", Base: old, Commit: newHead}
		pair := read(comparison).(viewerComparison)
		if len(pair.Files) != 1 || pair.Files[0].Path != "code.txt" {
			t.Fatalf("child comparison: %+v", pair)
		}
		comparison.Path = "code.txt"
		if diff := read(comparison).(viewerContent); !strings.Contains(diff.Text, "+two") || !strings.Contains(diff.Text, "-one") {
			t.Fatal(diff)
		}
		for _, bad := range []string{"--all", parentBase, "HEAD", old[:8]} {
			comparison.Base = bad
			if _, err := readWorkspaceView(t.Context(), source, domain.Task{}, "", "", comparison); err == nil {
				t.Errorf("accepted base %q", bad)
			}
		}
		if runViewerFixtureGit(t, childDir, "rev-parse", "HEAD") != newHead || runViewerFixtureGit(t, dir, "rev-parse", "HEAD") != commit {
			t.Fatal("comparison moved a checkout")
		}
		t.Log("pointer-only commit and baseline both list the changed gitlink and show its full IDs")

		writeViewerFixture(t, childDir, "code.txt", "dirty child worktree\n")
		writeViewerFixture(t, childDir, "untracked.txt", "untracked child data\n")
		dirty := read(WorkspaceViewerRequest{View: "state"}).(viewerState)
		if len(dirty.Uncommitted) != 1 || dirty.Uncommitted[0].Submodule != child ||
			dirty.Uncommitted[0].Gitlink != nil || dirty.Version == state.Version {
			t.Fatalf("parent should show dirt separately from a pointer change: %+v", dirty.Uncommitted)
		}
		if diff := read(WorkspaceViewerRequest{View: "diff", Scope: "uncommitted", Path: child}).(viewerContent); diff.Text != "" {
			t.Fatalf("unchanged pointer produced a parent diff: %+v", diff)
		}
		if summary := read(WorkspaceViewerRequest{View: "state", Summary: true}).(viewerState); summary.Version != dirty.Version {
			t.Fatalf("summary missed submodule dirt: %s, want %s", summary.Version, dirty.Version)
		}
		runViewerFixtureGit(t, childDir, "checkout", "--force", "--detach", old)
		state = read(WorkspaceViewerRequest{View: "state"}).(viewerState)
		assertLink(state.Uncommitted, viewerGitlink{Old: newHead, New: old})
		if state.Uncommitted[0].Submodule != child {
			t.Fatalf("pointer change lost untracked child dirt: %+v", state.Uncommitted)
		}
		assertPreview("uncommitted", newHead, old)
		summary := read(WorkspaceViewerRequest{View: "state", Summary: true}).(viewerState)
		if summary.Version == dirty.Version || summary.Version != state.Version {
			t.Fatalf("summary did not track the checked-out pointer")
		}
		runViewerFixtureGit(t, dir, "add", "--force", "--", child)
		state = read(WorkspaceViewerRequest{View: "state"}).(viewerState)
		assertLink(state.Uncommitted, viewerGitlink{Old: newHead, New: old})
		assertPreview("uncommitted", newHead, old)
		runViewerFixtureGit(t, childDir, "checkout", "--detach", newHead)
		state = read(WorkspaceViewerRequest{View: "state"}).(viewerState)
		assertLink(state.Uncommitted, viewerGitlink{Old: newHead, Index: old, New: newHead})
		assertPreview("uncommitted", newHead, old)
		assertPreview("uncommitted", old, newHead)
		t.Log("worktree-only, staged, and divergent index/worktree pointers show without child file changes")
	})
}

func TestWorkspaceViewerDiscoversGitlinksAtDeepPaths(t *testing.T) {
	testViewerGitSources(t, func(t *testing.T, dir string, source viewerFS) {
		runViewerFixtureGit(t, dir, "init", "-b", "main")
		for i := range 520 {
			if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("folder-%03d", i)), 0700); err != nil {
				t.Fatal(err)
			}
		}
		deep := "folder-519/" + strings.Repeat("layer/", 13) + "repository"
		folder := filepath.Join(dir, filepath.FromSlash(deep))
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
		runViewerFixtureGit(t, folder, "init", "-b", "main")
		writeViewerFixture(t, folder, "deep.txt", "deep data")
		runViewerFixtureGit(t, folder, "add", "deep.txt")
		runViewerFixtureGit(t, folder, "commit", "-m", "Deep submodule")
		head := runViewerFixtureGit(t, folder, "rev-parse", "HEAD")
		runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+","+deep)
		value, err := readWorkspaceView(t.Context(), source, domain.Task{}, "Workspace", "parent-repository", WorkspaceViewerRequest{View: "state"})
		if err != nil {
			t.Fatal(err)
		}
		state := value.(viewerState)
		if len(state.Items) != 2 || state.viewerRepositories.Truncated || state.Items[1].ID != deep || !state.Items[1].Readable {
			t.Fatalf("wide and deep scan: %+v", state.viewerRepositories)
		}
		got, err := readWorkspaceView(t.Context(), source, domain.Task{}, "Workspace", "parent-repository",
			WorkspaceViewerRequest{View: "file", Repo: deep, Path: "deep.txt"})
		if err != nil || got.(viewerContent).Text != "deep data" {
			t.Fatalf("read discovered repository: %+v, %v", got, err)
		}
	})
}

func TestWorkspaceViewerGitlinksSurviveLargeDirectoryScan(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 137,256-directory fixture")
	}
	testViewerGitSources(t, func(t *testing.T, dir string, source viewerFS) {
		isolateViewerGitConfig(t)
		const sub = "zsub"
		subDir := filepath.Join(dir, sub)
		if err := os.Mkdir(subDir, 0700); err != nil {
			t.Fatal(err)
		}
		runViewerFixtureGit(t, subDir, "init", "-b", "main")
		writeViewerFixture(t, subDir, "source.txt", "submodule content\n")
		runViewerFixtureGit(t, subDir, "add", "source.txt")
		runViewerFixtureGit(t, subDir, "commit", "-m", "Submodule source")
		head := runViewerFixtureGit(t, subDir, "rev-parse", "HEAD")
		runViewerFixtureGit(t, dir, "init", "-b", "main")
		writeViewerFixture(t, dir, ".gitmodules", "[submodule \"zsub\"]\n path = zsub\n url = ./unused\n")
		runViewerFixtureGit(t, dir, "add", ".gitmodules")
		runViewerFixtureGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+","+sub)
		runViewerFixtureGit(t, dir, "commit", "-m", "Register submodule")
		runViewerFixtureGit(t, dir, "submodule", "absorbgitdirs", sub)

		var buildTree func(string, int)
		buildTree = func(parent string, levels int) {
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			if levels == 0 {
				return
			}
			for _, letter := range "abcdefg" {
				buildTree(filepath.Join(parent, string(letter)), levels-1)
			}
		}
		buildTree(filepath.Join(dir, "build"), 6)
		runViewerFixtureGit(t, filepath.Join(dir, "build", "a"), "init", "-b", "main")

		start := time.Now()
		repos, err := source.repositories(t.Context(), false)
		t.Logf("discovery took %s, timed out=%t, listed=%d repositories", time.Since(start).Round(time.Millisecond), repos.DeadlineReached, len(repos.Items))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(repos.Items, func(repo viewerRepository) bool {
			return repo.ID == sub && repo.Readable && repo.Head == head
		}) {
			t.Fatalf("registered submodule disappeared: %+v", repos)
		}
		if len(repos.Items) != 2 || repos.Truncated {
			t.Fatalf("discovery must only list the root and registered gitlink: %+v", repos)
		}
		read, err := readWorkspaceView(t.Context(), source, domain.Task{}, "Workspace", "parent-repository",
			WorkspaceViewerRequest{View: "file", Repo: sub, Path: "source.txt"})
		if err != nil || read.(viewerContent).Text != "submodule content\n" {
			t.Fatalf("read registered submodule: %+v, %v", read, err)
		}
	})
}

func TestWorkspaceTerminalNativeChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux PTY")
	}
	f := newCollaborationDuplicateFixture(t)
	root, err := f.service.WorkspaceTerminalTarget(t.Context(), f.task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := root.Directory()
	runViewerFixtureGit(t, dir, "init", "-b", "main")
	child := filepath.Join(dir, "application")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	runViewerFixtureGit(t, child, "init", "-b", "main")
	writeViewerFixture(t, child, "source", "first")
	runViewerFixtureGit(t, child, "add", "source")
	runViewerFixtureGit(t, child, "commit", "-m", "first")
	runViewerFixtureGit(t, dir, "add", "application")
	target, err := f.service.TerminalRepository(t.Context(), root, f.task.ID, "application")
	if err != nil || target.Directory() != child || target.Scope(domain.Session{}) != root.Scope(domain.Session{}) {
		t.Fatalf("target %s %v", target.Directory(), err)
	}
	t.Setenv("SHELL", "/bin/sh")
	proc, err := f.service.StartWorkspaceTerminal(t.Context(), target, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	if _, err := proc.Write([]byte("pwd -P\n")); err != nil {
		t.Fatal(err)
	}
	output := make(chan string, 1)
	go func() {
		buf := make([]byte, 4096)
		var text string
		for !strings.Contains(text, child) {
			n, err := proc.Read(buf)
			text += string(buf[:n])
			if err != nil {
				break
			}
		}
		output <- text
	}()
	select {
	case got := <-output:
		if !strings.Contains(got, child) {
			t.Errorf("cwd %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no child path")
	}
	if err := os.Rename(child, child+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), child); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.StartWorkspaceTerminal(t.Context(), target, 80, 24); !errors.Is(err, ErrViewerRepository) {
		t.Errorf("replaced child: %v", err)
	}
}
