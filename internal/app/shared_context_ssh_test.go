package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/prompt"
)

type snapshotHost struct {
	counts *viewerSSHCounts
	dir    string
	ws     domain.Workspace
}

func snapshotHosts(t *testing.T) (*Service, snapshotHost, snapshotHost) {
	t.Helper()
	return snapshotHostsAt(t, t.TempDir(), t.TempDir())
}

func snapshotHostsAt(t *testing.T, firstDir, secondDir string) (*Service, snapshotHost, snapshotHost) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("loopback host uses POSIX shell")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AHA2_AGENT_PROXY_HELPER", "")
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	var pins []byte
	newHost := func(bind, dir string) snapshotHost {
		t.Helper()
		counts := new(viewerSSHCounts)
		r := loopbackSSHFixture(t, counts, bind, dir)
		pin, err := os.ReadFile(r.KnownHostsPaths[0])
		if err != nil {
			t.Fatal(err)
		}
		pins = append(pins, pin...)
		return snapshotHost{counts: counts, dir: dir, ws: domain.Workspace{
			ID: "workspace-1", Transport: "ssh", RootPath: ".", Platform: r.Platform, AgentAPIMode: "auto",
			SSHHost: r.Host, SSHPort: r.Port, SSHUser: r.User, SSHAuth: r.Auth, SSHPassword: r.Password,
		}}
	}
	second := "127.0.0.1"
	if runtime.GOOS == "linux" {
		second = "127.0.0.2"
	}
	a, b := newHost("127.0.0.1", firstDir), newHost(second, secondDir)
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), pins, 0600); err != nil {
		t.Fatal(err)
	}
	s, db := newAgentAPIProxyTestService(t)
	s.sharedContexts = map[string]*sharedContextState{}
	s.latestShared = map[string]string{}
	s.prompts = prompt.NewEngine(db)
	return s, a, b
}

func TestSSHSharedSnapshotRotation(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("requires Node helper")
	}
	s, a, b := snapshotHosts(t)
	ctx := t.Context()
	input := prompt.BuildInput{
		Task:             domain.Task{ID: "task-rotation", ProjectID: "project-1"},
		Agent:            domain.TaskAgent{AgentID: "main", Role: "main"},
		KnowledgeEnabled: true,
		ProjectKnowledge: []domain.KnowledgeEntry{{
			ID: "note", Slug: "note", Scope: "project", Title: "Note", Body: "Knowledge body", Revision: 1,
		}},
		Skills: []domain.Skill{{
			ID: "one", PackageSlug: "one", Name: "one", Scope: "global", Enabled: true, Version: 1,
			PackageFiles: []domain.SkillFile{{Path: "SKILL.md", Content: "Skill body"}},
		}},
	}
	seen := map[string]bool{}
	var root string
	for _, step := range []struct {
		name    string
		host    snapshotHost
		rewrite bool
	}{
		{"cold", a, true},
		{"hot", a, false},
		{"deleted", a, true},
		{"switch", b, true},
		{"hot-again", b, false},
	} {
		host := step.host
		if step.name == "deleted" {
			if root == "" || !filepath.IsLocal(root) {
				t.Fatal("invalid fixture snapshot")
			}
			if err := os.RemoveAll(filepath.Join(host.dir, root)); err != nil {
				t.Fatal(err)
			}
		}
		// Leave old proxies alive. A stale URL would return a different Turn ID.
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && r.URL.Path == "/api/v1/agent/capabilities" ||
				r.Method == "POST" && r.URL.Path == coreMCPPath {
				fmt.Fprint(w, step.name)
				return
			}
			http.NotFound(w, r)
		}))
		defer target.Close()
		s.agentAPIURL = target.URL
		setup, err := s.prepareAgentAPIForTurn(ctx, host.ws, input.Task, ".", "codex")
		if err != nil {
			t.Fatal(err)
		}
		if setup.Proxy == nil || setup.Path != agentAPIPathStdioNode {
			t.Fatalf("%s: no Node proxy: %s", step.name, setup.Path)
		}
		defer setup.Proxy.Close()
		if seen[setup.URL] {
			t.Fatal("proxy URL reused")
		}
		seen[setup.URL] = true
		input.Workspace, input.AgentAPIURL, input.CurrentTurnID = host.ws, setup.URL, step.name
		result, err := s.prompts.Build(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		if root != "" && result.SharedRoot != root {
			t.Fatal("port change invalidated snapshot")
		}
		root = result.SharedRoot
		files := map[string]string{}
		for _, item := range result.SharedManifest {
			files[item.Path] = item.Content
		}
		api := filepath.Join(host.dir, root, "agent-api.md")
		// Keep the inode open so a reset cannot receive the same inode number.
		var before *os.File
		if !step.rewrite {
			before, err = os.Open(api)
			if err != nil {
				t.Errorf("%s: no snapshot to reuse: %v", step.name, err)
			} else {
				defer before.Close()
			}
		}
		release, err := s.materializeSharedContext(ctx, host.ws, ".", root, files)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		release()
		for _, name := range []string{"agent-api.md", "knowledge/project/note.md", "skills/global/one/SKILL.md"} {
			path := filepath.Join(root, name)
			body, err := os.ReadFile(filepath.Join(host.dir, path))
			if err != nil || files[path] == "" || string(body) != files[path] || strings.Contains(string(body), setup.URL) {
				t.Errorf("%s: missing or incorrect %s: %v", step.name, name, err)
			}
		}
		if before != nil {
			original, statErr := before.Stat()
			after, err := os.Stat(api)
			if err != nil || statErr != nil || !os.SameFile(original, after) {
				t.Errorf("%s: snapshot was not retained", step.name)
			}
		}
		t.Setenv("AHA2_AGENT_API_URL", setup.URL)
		servers, _ := s.mcpRuntimeForTurn(ctx, input.Task, "main", setup.URL, "")
		var mcp string
		for _, server := range servers {
			if server.Name == coreMCPName {
				mcp = server.URL
			}
		}
		client := target.Client()
		verify := func(res *http.Response, err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != http.StatusOK || string(body) != step.name {
				t.Fatalf("%s: wrong proxy", step.name)
			}
		}
		verify(client.Get(os.Getenv("AHA2_AGENT_API_URL") + "/api/v1/agent/capabilities"))
		verify(client.Post(mcp, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"capabilities","arguments":{}}}`)))
	}
}

func TestSSHSharedSnapshotLeases(t *testing.T) {
	s, a, b := snapshotHosts(t)
	root := func(hash string) string { return ".aha2-context/task-1/shared-" + strings.Repeat(hash, 64) }
	old, newer := root("a"), root("b")
	acquire := func(host snapshotHost, dir string) func() {
		t.Helper()
		release, err := s.materializeSharedContext(t.Context(), host.ws, ".", dir, map[string]string{dir + "/note.md": "body"})
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	// A switches revisions while B keeps using its own copy of the old one.
	first := acquire(a, old)
	if err := os.RemoveAll(filepath.Join(a.dir, old)); err != nil {
		t.Fatal(err)
	}
	second := acquire(a, old) // Repair must retain the first lease.
	other := acquire(b, old)
	next := acquire(a, newer)
	var wg sync.WaitGroup
	wg.Go(first)
	wg.Go(first) // release is idempotent
	wg.Go(other)
	wg.Wait()
	for _, host := range []snapshotHost{a, b} {
		if _, err := os.Stat(filepath.Join(host.dir, old, "note.md")); err != nil {
			t.Fatal(err)
		}
	}
	second()
	if _, err := os.Stat(filepath.Join(a.dir, old)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("last reference did not retire A's old copy: %v", err)
	}
	next()
	if _, err := os.Stat(filepath.Join(b.dir, old, "note.md")); err != nil {
		t.Fatalf("lost B's latest snapshot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(a.dir, newer, "note.md")); err != nil {
		t.Fatalf("lost A's latest snapshot: %v", err)
	}
}

func TestSSHSharedSnapshotErrors(t *testing.T) {
	s, a, _ := snapshotHosts(t)
	root := ".aha2-context/task-1/shared-" + strings.Repeat("a", 64)
	files := map[string]string{root + "/one.md": "one", root + "/two words [1] '说明'.md": "two"}
	acquire := func(wantError bool) func() {
		t.Helper()
		release, err := s.materializeSharedContext(t.Context(), a.ws, ".", root, files)
		if (err != nil) != wantError || (release == nil) != wantError {
			t.Fatalf("want error %t, got %v, lease=%t", wantError, err, release != nil)
		}
		return release
	}
	held := acquire(false)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if release, err := s.materializeSharedContext(canceled, a.ws, ".", root, files); !errors.Is(err, context.Canceled) || release != nil {
		t.Fatalf("canceled check returned err=%v lease=%t", err, release != nil)
	}
	file := filepath.Join(a.dir, root, "two words [1] '说明'.md")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	acquire(true) // Never reset an active reader's partial tree.
	if _, err := os.Stat(filepath.Join(a.dir, root, "one.md")); err != nil {
		t.Fatal(err)
	}
	held()
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	acquire(true) // Wrong file type is a check failure, not a cache miss.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(os.Getenv("HOME"), "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	tar := filepath.Join(bin, "tar")
	if err := os.WriteFile(tar, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	acquire(true) // Repair failed.
	if err := os.Remove(tar); err != nil {
		t.Fatal(err)
	}
	acquire(false)()
	for name, want := range files {
		if got, err := os.ReadFile(filepath.Join(a.dir, name)); err != nil || string(got) != want {
			t.Fatalf("failed to restore %s: %v", name, err)
		}
	}
}

func TestSSHSharedSnapshotFailedRepair(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprintf("active=%t", active), func(t *testing.T) {
			s, a, _ := snapshotHosts(t)
			root := ".aha2-context/task-1/shared-" + strings.Repeat("a", 64)
			files := map[string]string{root + "/one.md": "one", root + "/two.md": "two"}
			acquire := func(wantError bool) func() {
				t.Helper()
				release, err := s.materializeSharedContext(t.Context(), a.ws, ".", root, files)
				if (err != nil) != wantError || (release == nil) != wantError {
					t.Fatalf("want error %t, got %v, lease=%t", wantError, err, release != nil)
				}
				return release
			}
			held := acquire(false)
			if !active {
				held()
			}
			if err := os.RemoveAll(filepath.Join(a.dir, root)); err != nil {
				t.Fatal(err)
			}
			// Extract all entries, then corrupt one file and report failure. A
			// subsequent readability check alone cannot detect this failed write.
			home := os.Getenv("HOME")
			bin := filepath.Join(home, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			tar, err := exec.LookPath("tar")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tar, filepath.Join(bin, "real-tar")); err != nil {
				t.Fatal(err)
			}
			const wrapper = `#!/bin/sh
set -eu
"$HOME/bin/real-tar" "$@"
if [ ! -f "$HOME/writes" ]; then
  echo failed > "$HOME/writes"
  : > "$4/one.md"
  exit 1
fi
echo restored >> "$HOME/writes"
`
			if err := os.WriteFile(filepath.Join(bin, "tar"), []byte(wrapper), 0700); err != nil {
				t.Fatal(err)
			}
			acquire(true)
			check := func(name, want string) {
				t.Helper()
				if got, err := os.ReadFile(filepath.Join(a.dir, root, name)); err != nil || string(got) != want {
					t.Fatalf("%s: got %q, want %q, err=%v", name, got, want, err)
				}
			}
			check("one.md", "")
			check("two.md", "two")
			if active {
				acquire(true) // No reset or new lease while the original reader is active.
				check("one.md", "")
				held()
			}
			for turn := range 2 {
				before := a.counts.handshakes.Load()
				release := acquire(false)
				check("one.md", "one")
				check("two.md", "two")
				release()
				if n := a.counts.handshakes.Load() - before; turn == 1 && n != 2 {
					t.Fatalf("hot Turn used %d SSH connections, want one check and one prune", n)
				}
			}
			if got, err := os.ReadFile(filepath.Join(home, "writes")); err != nil || string(got) != "failed\nrestored\n" {
				t.Fatalf("expected one failed extraction and one rebuild, got %q: %v", got, err)
			}
		})
	}
}

func TestSSHSharedSnapshotIdentityChange(t *testing.T) {
	for _, change := range []string{"login", "endpoint"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			s, a, b := snapshotHostsAt(t, dir, dir)
			if change == "login" {
				b = a
				b.ws.SSHUser = "another-user"
			}
			old := ".aha2-context/task-1/shared-" + strings.Repeat("a", 64)
			newer := ".aha2-context/task-1/shared-" + strings.Repeat("b", 64)
			acquire := func(host snapshotHost, root, body string) func() {
				t.Helper()
				release, err := s.materializeSharedContext(t.Context(), host.ws, ".", root, map[string]string{root + "/note.md": body})
				if err != nil {
					t.Fatal(err)
				}
				return release
			}
			check := func(root, want string) {
				t.Helper()
				if got, err := os.ReadFile(filepath.Join(dir, root, "note.md")); err != nil || string(got) != want {
					t.Fatalf("active snapshot %q: got %q, err=%v", want, got, err)
				}
			}
			first := acquire(a, old, "old")
			second := acquire(b, newer, "new")
			check(old, "old")
			check(newer, "new")
			first()
			check(newer, "new")
			second()
			check(newer, "new")
			if _, err := os.Stat(filepath.Join(dir, old)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("released snapshot survived pruning by the new identity: %v", err)
			}
		})
	}
}
