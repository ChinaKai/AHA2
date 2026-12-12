package backend

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestAgyWorkspaceChecks(t *testing.T) {
	shell := "bash"
	if runtime.GOOS == "windows" {
		shell = "powershell.exe"
	}
	for _, executable := range []string{shell, "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("%s is unavailable", executable)
		}
	}
	ctx := context.Background()
	root := t.TempDir()
	git := func(path string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = path
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", args[0], err, out)
		}
	}
	write := func(directory, path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(directory, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git(root, "init", "-q")
	write(root, "tracked file", "HEAD")
	git(root, "add", "tracked file")
	git(root, "-c", "user.name=Agy Test", "-c", "user.email=agy-test@example.invalid", "commit", "-qm", "fixture")
	request := Request{Runner: workspace.LocalRunner{}, WorkDir: root, AgyWorkspaceRoot: root}
	if _, err := prepareAgyWorkspaceCheck(ctx, request, false); err == nil {
		t.Fatal("main checkout accepted for write mode")
	}

	worktree := filepath.Join(t.TempDir(), "task")
	if runtime.GOOS == "windows" {
		git(root, "worktree", "add", "-q", "--detach", worktree)
		request.WorkDir = worktree
		for _, readOnly := range []bool{true, false} {
			if _, err := prepareAgyWorkspaceCheck(ctx, request, readOnly); err != nil {
				t.Fatalf("worktree outside the Windows Workspace root rejected, read-only=%v: %v", readOnly, err)
			}
		}
		worktree = filepath.Join(root, "task")
	}
	git(root, "worktree", "add", "-q", "--detach", worktree)
	request.WorkDir = worktree
	if _, err := prepareAgyWorkspaceCheck(ctx, request, false); err != nil {
		t.Fatalf("linked worktree rejected for write mode: %v", err)
	}
	fingerprint := func() string {
		t.Helper()
		check, err := prepareAgyWorkspaceCheck(ctx, request, true)
		if err != nil {
			t.Fatal(err)
		}
		return check.fingerprint
	}
	write(worktree, "tracked file", "before")
	write(worktree, "untracked file", "before")
	original := fingerprint()
	if fingerprint() != original {
		t.Fatal("repeated checks differ on an unchanged worktree")
	}
	write(worktree, "tracked file", "after")
	trackedChanged := fingerprint()
	if trackedChanged == original {
		t.Fatal("tracked content change with the same status was missed")
	}
	write(worktree, "untracked file", "after")
	if fingerprint() == trackedChanged {
		t.Fatal("untracked content change with the same status was missed")
	}
	beforeStage := fingerprint()
	git(worktree, "add", "tracked file")
	staged := fingerprint()
	if staged == beforeStage {
		t.Fatal("staged changes were missed")
	}
	git(worktree, "-c", "user.name=Agy Test", "-c", "user.email=agy-test@example.invalid", "commit", "-qm", "advance HEAD")
	if fingerprint() == staged {
		t.Fatal("HEAD change was missed")
	}

	runner := &agyWorkspaceRecordingRunner{}
	request.Runner = runner
	read, err := prepareAgyWorkspaceCheck(ctx, request, true)
	if err != nil {
		t.Fatal(err)
	}
	if runner.gitChecks != 1 {
		t.Fatal("the initial fingerprint did not invoke Git exactly once")
	}
	writable, err := prepareAgyWorkspaceCheck(ctx, request, false)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(worktree, ".git")
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	runner.gitChecks = 0
	// Keep the destination valid while changing the exact marker contents.
	write(worktree, ".git", string(bytes.TrimRight(data, "\r\n")))
	for _, snapshot := range []agyWorkspaceSnapshot{read, writable} {
		if err := snapshot.verify(ctx, request); err == nil || !strings.Contains(err.Error(), "Git metadata changed") {
			t.Fatalf("changed .git marker was accepted: %v", err)
		}
	}
	write(worktree, ".git", "invalid marker\n")
	if _, err := prepareAgyWorkspaceCheck(ctx, request, true); err == nil {
		t.Fatal("read-only Turn accepted an invalid .git marker")
	}
	if runner.gitChecks != 0 {
		t.Fatal("the workspace check invoked Git after .git changed")
	}
}

type agyWorkspaceRecordingRunner struct {
	workspace.LocalRunner
	gitChecks int
}

func (r *agyWorkspaceRecordingRunner) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	if command.Env["AHA2_AGY_CHECK"] == "read" ||
		(command.Executable == "bash" && len(command.Args) == 4 &&
			command.Args[2] == "aha2-agy-workspace" && command.Args[3] == "read") {
		r.gitChecks++
	}
	return r.LocalRunner.Run(ctx, command, onLine)
}

func TestAgyInplaceWorkspaceRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy workspace checks use Bash")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	metadata := filepath.Join(root, ".git")
	if err := os.Mkdir(metadata, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, workDir, want string }{
		{"plain workspace", root, root},
		{"trailing slash", root + "/", root},
		{"empty", "", ""},
		{"relative", ".", ""},
		{"symlink", alias, ""},
		{"missing", filepath.Join(root, "missing"), ""},
		{"parent traversal", alias + "/..", ""},
		{"git metadata", metadata, ""},
		{"filesystem root", "/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checkAgyWorkspaceRoot(t.Context(), workspace.LocalRunner{}, tc.workDir)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("resolved root = %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}

// Inplace write Turns run in the Workspace root itself. A Git root records its
// checkout metadata plus a digest of the Git config and hooks; a root without
// any .git entry is a folder Workspace with no Git metadata to record.
func TestAgyInplaceWriteWorkspaceCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy workspace checks use Bash here; Windows has its own fixture")
	}
	for _, executable := range []string{"bash", "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("%s is unavailable", executable)
		}
	}
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	main := filepath.Join(dir, "main")
	git("init", "-q", main)
	git("-C", main, "-c", "user.name=Agy Test", "-c", "user.email=agy-test@example.invalid", "commit", "-qm", "fixture", "--allow-empty")
	linked := filepath.Join(dir, "linked")
	git("-C", main, "worktree", "add", "-q", "--detach", linked)
	folder := filepath.Join(dir, "folder")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	request := func(root string) Request {
		return Request{Runner: workspace.LocalRunner{}, WorkDir: root, AgyWorkspaceRoot: root, AgyInplace: true}
	}

	for _, root := range []string{main, linked} {
		check, err := prepareAgyWorkspaceCheck(ctx, request(root), false)
		if err != nil || check.folder || check.admin == "" || check.metadata.Directory != root {
			t.Fatalf("inplace Git root %s: check = %+v, err = %v", root, check, err)
		}
		if err := os.WriteFile(filepath.Join(root, "agy-output.txt"), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := check.verify(ctx, request(root)); err != nil {
			t.Fatalf("an ordinary inplace write failed verification in %s: %v", root, err)
		}
	}

	hooks := filepath.Join(main, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	sample := filepath.Join(hooks, "pre-commit.sample")
	if err := os.WriteFile(sample, []byte("#!/bin/sh\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// git init may have created the sample as executable already.
	if err := os.Chmod(sample, 0600); err != nil {
		t.Fatal(err)
	}
	for name, tamper := range map[string]func() error{
		"config": func() error {
			file, err := os.OpenFile(filepath.Join(main, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			defer file.Close()
			_, err = file.WriteString("[core]\n\thooksPath = /tmp/elsewhere\n")
			return err
		},
		"config.worktree": func() error {
			return os.WriteFile(filepath.Join(main, ".git", "config.worktree"), []byte("[core]\n\tfsmonitor = true\n"), 0600)
		},
		"hook made executable": func() error { return os.Chmod(sample, 0700) },
		"hook renamed":         func() error { return os.Rename(sample, filepath.Join(hooks, "pre-commit")) },
		"hook directory linked": func() error {
			if err := os.Rename(hooks, hooks+"-real"); err != nil {
				return err
			}
			return os.Symlink(hooks+"-real", hooks)
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Each case starts from the clean checkout state above.
			check, err := prepareAgyWorkspaceCheck(ctx, request(main), false)
			if err != nil {
				t.Fatal(err)
			}
			restore := snapshotGitAdmin(t, filepath.Join(main, ".git"))
			defer restore()
			if err := tamper(); err != nil {
				t.Fatal(err)
			}
			if err := check.verify(ctx, request(main)); err == nil || !strings.Contains(err.Error(), "Git config or hooks were modified") {
				t.Fatalf("%s was not detected: %v", name, err)
			}
		})
	}

	check, err := prepareAgyWorkspaceCheck(ctx, request(folder), false)
	if err != nil || !check.folder || check.root != folder {
		t.Fatalf("folder Workspace: check = %+v, err = %v", check, err)
	}
	if err := check.verify(ctx, request(folder)); err != nil {
		t.Fatalf("folder Workspace failed verification: %v", err)
	}
	mismatched := request(folder)
	mismatched.WorkDir = main
	if _, err := prepareAgyWorkspaceCheck(ctx, mismatched, false); err == nil {
		t.Fatal("a folder inplace Turn accepted a working directory outside the root")
	}
	mismatched = request(main)
	mismatched.WorkDir = linked
	if _, err := prepareAgyWorkspaceCheck(ctx, mismatched, false); err == nil || !strings.Contains(err.Error(), "does not match the Workspace root") {
		t.Fatalf("a Git inplace Turn accepted a linked worktree as its working directory: %v", err)
	}
	// A dangling .git link marks a Git Workspace; it must not pass as a folder.
	broken := filepath.Join(dir, "broken")
	if err := os.Mkdir(broken, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(broken, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareAgyWorkspaceCheck(ctx, request(broken), false); err == nil {
		t.Fatal("a dangling .git link was treated as a folder Workspace")
	}
}

// snapshotGitAdmin restores config, config.worktree and hooks after a tamper
// case so the next case starts from the same Git state.
func snapshotGitAdmin(t *testing.T, gitDir string) func() {
	t.Helper()
	config, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		hooks := filepath.Join(gitDir, "hooks")
		if info, err := os.Lstat(hooks); err == nil && info.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(hooks)
			_ = os.Rename(hooks+"-real", hooks)
		}
		_ = os.Remove(filepath.Join(gitDir, "config.worktree"))
		if _, err := os.Stat(filepath.Join(hooks, "pre-commit")); err == nil {
			_ = os.Rename(filepath.Join(hooks, "pre-commit"), filepath.Join(hooks, "pre-commit.sample"))
		}
		_ = os.Chmod(filepath.Join(hooks, "pre-commit.sample"), 0600)
		if err := os.WriteFile(filepath.Join(gitDir, "config"), config, 0600); err != nil {
			t.Error(err)
		}
	}
}

// Layouts the fixed config/hooks digest cannot cover are refused before an
// inplace write Turn starts: symbolic links among the managed paths, and local
// config that loads other files or runs hooks from somewhere else. A default
// layout passes, and a Turn that adds such a key is caught afterwards.
func TestAgyInplaceWriteRefusesUncoverableGitLayouts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy workspace checks use Bash here; Windows has its own fixture")
	}
	for _, executable := range []string{"bash", "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("%s is unavailable", executable)
		}
	}
	ctx := t.Context()
	newRepo := func(t *testing.T) string {
		t.Helper()
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(ctx, "git", "init", "-q", root).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		if err := os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0700); err != nil {
			t.Fatal(err)
		}
		return root
	}
	gitConfig := func(t *testing.T, root string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, "git", append([]string{"-C", root, "config"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git config %v: %v: %s", args, err, out)
		}
	}
	request := func(root string) Request {
		return Request{Runner: workspace.LocalRunner{}, WorkDir: root, AgyWorkspaceRoot: root, AgyInplace: true}
	}
	outside := t.TempDir()
	for name, prepare := range map[string]func(t *testing.T, root string){
		"include.path": func(t *testing.T, root string) {
			gitConfig(t, root, "include.path", filepath.Join(outside, "extra.gitconfig"))
		},
		"includeIf path": func(t *testing.T, root string) {
			gitConfig(t, root, "includeIf.gitdir:"+root+"/.path", filepath.Join(outside, "extra.gitconfig"))
		},
		"custom core.hooksPath": func(t *testing.T, root string) {
			gitConfig(t, root, "core.hooksPath", outside)
		},
		"home core.hooksPath": func(t *testing.T, root string) {
			gitConfig(t, root, "core.hooksPath", "~/hooks")
		},
		"include in config.worktree": func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, ".git", "config.worktree"), []byte("[include]\n\tpath = /tmp/x\n"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"config symlink": func(t *testing.T, root string) {
			config := filepath.Join(root, ".git", "config")
			moved := filepath.Join(outside, "config-"+filepath.Base(root))
			if err := os.Rename(config, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, config); err != nil {
				t.Fatal(err)
			}
		},
		"config.worktree symlink": func(t *testing.T, root string) {
			if err := os.Symlink(filepath.Join(outside, "missing"), filepath.Join(root, ".git", "config.worktree")); err != nil {
				t.Fatal(err)
			}
		},
		"hooks symlink": func(t *testing.T, root string) {
			hooks := filepath.Join(root, ".git", "hooks")
			if err := os.RemoveAll(hooks); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, hooks); err != nil {
				t.Fatal(err)
			}
		},
		"dangling hooks symlink": func(t *testing.T, root string) {
			hooks := filepath.Join(root, ".git", "hooks")
			if err := os.RemoveAll(hooks); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "missing-hooks"), hooks); err != nil {
				t.Fatal(err)
			}
			gitConfig(t, root, "core.hooksPath", ".git/hooks")
		},
		"core.hooksPath to a dangling symlink": func(t *testing.T, root string) {
			link := filepath.Join(root, "hooks-link")
			if err := os.Symlink(filepath.Join(outside, "missing-hooks"), link); err != nil {
				t.Fatal(err)
			}
			gitConfig(t, root, "core.hooksPath", link)
		},
		"core.hooksPath through a symlink to the default hooks": func(t *testing.T, root string) {
			link := filepath.Join(root, "hooks-alias")
			if err := os.Symlink(filepath.Join(root, ".git", "hooks"), link); err != nil {
				t.Fatal(err)
			}
			gitConfig(t, root, "core.hooksPath", link)
		},
		"symlink inside hooks": func(t *testing.T, root string) {
			nested := filepath.Join(root, ".git", "hooks", "lib")
			if err := os.MkdirAll(nested, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "hook"), filepath.Join(nested, "pre-commit")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := newRepo(t)
			prepare(t, root)
			_, err := prepareAgyWorkspaceCheck(ctx, request(root), false)
			var layout *agyGitLayoutError
			if !errors.As(err, &layout) || !strings.Contains(err.Error(), "does not support this Git layout") {
				t.Fatalf("%s was not refused before the Turn: %v", name, err)
			}
		})
	}

	t.Run("default hooksPath passes and an added include is caught", func(t *testing.T) {
		root := newRepo(t)
		gitConfig(t, root, "core.hooksPath", ".git/hooks")
		check, err := prepareAgyWorkspaceCheck(ctx, request(root), false)
		if err != nil {
			t.Fatalf("core.hooksPath at the default hooks directory was refused: %v", err)
		}
		gitConfig(t, root, "include.path", filepath.Join(outside, "extra.gitconfig"))
		err = check.verify(ctx, request(root))
		if err == nil || !strings.Contains(err.Error(), "Git config or hooks were modified") {
			t.Fatalf("an include added during the Turn was not caught: %v", err)
		}
	})

	t.Run("default hooksPath passes before the hooks directory exists", func(t *testing.T) {
		for _, value := range []string{".git/hooks", ".git/hooks/", "./.git/hooks"} {
			root := newRepo(t)
			if err := os.RemoveAll(filepath.Join(root, ".git", "hooks")); err != nil {
				t.Fatal(err)
			}
			gitConfig(t, root, "core.hooksPath", value)
			if _, err := prepareAgyWorkspaceCheck(ctx, request(root), false); err != nil {
				t.Fatalf("core.hooksPath=%s without a hooks directory was refused: %v", value, err)
			}
			absolute := newRepo(t)
			if err := os.RemoveAll(filepath.Join(absolute, ".git", "hooks")); err != nil {
				t.Fatal(err)
			}
			gitConfig(t, absolute, "core.hooksPath", filepath.Join(absolute, ".git", "hooks"))
			if _, err := prepareAgyWorkspaceCheck(ctx, request(absolute), false); err != nil {
				t.Fatalf("an absolute default core.hooksPath without a hooks directory was refused: %v", err)
			}
		}
		// A missing directory with another name or parent is still custom.
		root := newRepo(t)
		gitConfig(t, root, "core.hooksPath", ".git/other-hooks")
		var layout *agyGitLayoutError
		if _, err := prepareAgyWorkspaceCheck(ctx, request(root), false); !errors.As(err, &layout) {
			t.Fatalf("a missing non-default hooks directory passed: %v", err)
		}
	})

	t.Run("a failed read is not reported as a change", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads unreadable files")
		}
		root := newRepo(t)
		check, err := prepareAgyWorkspaceCheck(ctx, request(root), false)
		if err != nil {
			t.Fatal(err)
		}
		hooks := filepath.Join(root, ".git", "hooks")
		if err := os.Chmod(hooks, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(hooks, 0700)
		err = check.verify(ctx, request(root))
		if err == nil || !strings.Contains(err.Error(), "could not re-check the Git config and hooks") {
			t.Fatalf("an unreadable hooks directory was not reported as a failed read: %v", err)
		}
	})
}

// An inherited CDPATH makes Bash's cd print the directory it changed to, which
// would corrupt the paths the check resolves with $(cd ... && pwd -P) and
// refuse the default hooks directory. Not parallel: it sets the process env.
func TestAgyInplaceWriteCheckIgnoresInheritedCDPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy workspace checks use Bash here; Windows has its own fixture")
	}
	for _, executable := range []string{"bash", "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("%s is unavailable", executable)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", root}, {"-C", root, "config", "core.hooksPath", ".git/hooks"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	t.Setenv("CDPATH", ".")
	request := Request{Runner: workspace.LocalRunner{}, WorkDir: root, AgyWorkspaceRoot: root, AgyInplace: true}
	check, err := prepareAgyWorkspaceCheck(t.Context(), request, false)
	if err != nil {
		t.Fatalf("CDPATH=. refused the default hooks directory: %v", err)
	}
	if err := check.verify(t.Context(), request); err != nil {
		t.Fatalf("CDPATH=. failed verification of an unchanged checkout: %v", err)
	}
}
