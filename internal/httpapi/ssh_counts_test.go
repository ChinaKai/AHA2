package httpapi

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Count successful handshakes, accepted sessions and exec requests separately.
// The only executable is sh -s with an isolated HOME and a synthetic transcript.
type transcriptCounts struct {
	handshakes, sessions, commands atomic.Int32
}

func newTranscriptSSH(t *testing.T, w *domain.Workspace) *transcriptCounts {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	password := rand.Text()
	config := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if meta.User() != "test" || string(p) != password {
			return nil, errors.New("denied")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	pin := knownhosts.Line([]string{listener.Addr().String()}, signer.PublicKey()) + "\n"
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(pin), 0600); err != nil {
		t.Fatal(err)
	}
	w.Transport, w.Locality, w.Platform = "ssh", "remote", "linux"
	w.SSHHost, w.SSHPort, w.SSHUser = "127.0.0.1", listener.Addr().(*net.TCPAddr).Port, "test"
	w.SSHAuth, w.SSHCredentialRef, w.SSHPassword = "password", "fixture", password
	counts := new(transcriptCounts)
	ctx := t.Context()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				counts.handshakes.Add(1)
				go ssh.DiscardRequests(requests)
				for peer := range channels {
					if peer.ChannelType() != "session" {
						_ = peer.Reject(ssh.UnknownChannelType, "session only")
						continue
					}
					ch, requests, err := peer.Accept()
					if err != nil {
						return
					}
					counts.sessions.Add(1)
					func() {
						defer ch.Close()
						var payload struct{ Command string }
						req := <-requests
						if req == nil || req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil || payload.Command != "sh -s" {
							return
						}
						counts.commands.Add(1)
						_ = req.Reply(true, nil)
						cmd := exec.CommandContext(ctx, "sh", "-s")
						cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
						cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
						var status uint32
						if cmd.Run() != nil {
							status = 1
						}
						_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
					}()
				}
			}()
		}
	}()
	return counts
}

func TestSSHRefreshCounts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX transcript fixture")
	}
	f := newTaskDetailFixture(t, true)
	ctx := t.Context()
	w, err := f.database.Workspace(ctx, f.task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	counts := newTranscriptSSH(t, &w)
	if err := f.database.UpdateWorkspaceConfig(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateWorkspaceDetection(ctx, w); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: f.database, app: f.app, secrets: &fakeSecretStore{values: map[string]string{w.SSHCredentialRef: w.SSHPassword}}}
	session := domain.BackendSession{
		ID: "fixture", Backend: "codex", ProviderSession: "mock", Status: "active", TaskID: f.task.ID, AgentID: "main",
		WorkspaceID: w.ID, ModelID: "model-detail-parallel", CreatedAt: time.Now().UTC(),
	}
	const record = `{"payload":{"type":"token_count","info":{"model_context_window":200,"last_token_usage":{"input_tokens":50}}}}` + "\n"
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "mock.jsonl"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		provider string
		exists   bool
	}{{"mock", true}, {"missing", false}} {
		session.ProviderSession = tc.provider
		if err := f.database.UpsertBackendSession(ctx, session); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
			req.SetPathValue("id", f.task.ID)
			rec := httptest.NewRecorder()
			s.taskDetail(rec, req)
			var detail struct {
				Turns []domain.Turn `json:"turns"`
			}
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &detail) != nil || len(detail.Turns) != 1 {
				t.Fatal("bad detail")
			}
			if (usageNumber(detail.Turns[0].Usage, "context_tokens") == 50) != tc.exists {
				t.Fatal("wrong occupancy")
			}
			// A cold detail read samples the transcript independently of
			// the viewer. The subsequent panel read should hit that sample.
			if i == 0 {
				cold := [3]int32{counts.handshakes.Load(), counts.sessions.Load(), counts.commands.Load()}
				t.Logf("detail only, exists=%v, handshake/session/exec=%v", tc.exists, cold)
				if cold != [3]int32{1, 1, 1} {
					t.Fatalf("unexpected detail reads: %v", cold)
				}
			}
			data, err := s.loadAgentContext(ctx, agentContextKey{task: f.task.ID, agent: "main"})
			if err != nil {
				t.Fatal(err)
			}
			metrics := data["context"].(map[string]any)["metrics"].(map[string]any)
			if metrics["session_exists"] != tc.exists || tc.exists && metrics["session_size_bytes"] != int64(len(record)) {
				t.Fatal("wrong transcript size")
			}
		}
		got := [3]int32{counts.handshakes.Swap(0), counts.sessions.Swap(0), counts.commands.Swap(0)}
		t.Logf("two detail + context refreshes, exists=%v, handshake/session/exec=%v", tc.exists, got)
		if got != [3]int32{1, 1, 1} {
			t.Errorf("redundant reads: %v", got)
		}
	}
}
