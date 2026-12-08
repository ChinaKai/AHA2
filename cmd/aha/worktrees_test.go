package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/instancelock"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestWorktreesCLIUsesExistingDataAndRefusesOnlinePrune(t *testing.T) {
	t.Setenv("AHA2_DATA_DIR", "")
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	git("-c", "user.name=AHA2 Test", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-m", "base")
	orphan := filepath.Join(t.TempDir(), "orphan checkout")
	git("worktree", "add", "-b", "aha/task_123_cli", orphan)

	var stdout, stderr bytes.Buffer
	call := func(mode, dataDir string) int {
		stdout.Reset()
		stderr.Reset()
		return worktreesCommand([]string{mode, "--repo", repo, "--data-dir", dataDir}, &stdout, &stderr)
	}
	dataDir := filepath.Join(t.TempDir(), "missing data")
	if code := call("inspect", dataDir); code == 0 {
		t.Fatal("inspection accepted a missing database")
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("inspection created a data directory: %v", err)
	}
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Exercise URI escaping with an existing database directory containing '#'.
	dataDir = filepath.Join(t.TempDir(), "data #")
	dbPath := filepath.Join(database.DataDir(), "aha2.db")
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "aha2.db"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := call("inspect", dataDir); code != 0 || !strings.Contains(stdout.String(), `"branch": "aha/task_123_cli"`) {
		t.Fatalf("inspect exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
	if _, err := os.Stat(filepath.Join(dataDir, instancelock.FileName)); !os.IsNotExist(err) {
		t.Fatalf("inspection created an instance lock: %v", err)
	}
	lock, err := instancelock.Acquire(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if code := call("prune", dataDir); code == 0 || !strings.Contains(stderr.String(), instancelock.ErrHeld.Error()) {
		t.Fatalf("online prune exit=%d stderr=%s", code, &stderr)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if code := call("prune", dataDir); code != 0 || !strings.Contains(stdout.String(), `"removed": true`) {
		t.Fatalf("prune exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("prune left checkout: %v", err)
	}
}
