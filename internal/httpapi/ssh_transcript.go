package httpapi

import (
	"context"
	"crypto/sha256"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Detail and context requests can follow every SSE update. Share only the
// display metrics, never a runner, transcript text or an authorization result.
type sshTranscript struct {
	sample runtimeContextSample
	size   int64
	exists bool
}

type sshTranscriptKey struct {
	project, workspace, device, root, dir       string
	host, user, auth, credential, platform      string
	port                                        int
	password                                    [32]byte
	updated                                     time.Time
	task, agent, session, provider, backend     string
	codexAccount, claudeAccount, identity, turn string
	terminal                                    bool
}

type sshTranscriptRead struct {
	done    chan struct{}
	expires time.Time
	value   sshTranscript
}

type sshTranscriptCache struct {
	mu    sync.Mutex
	reads map[sshTranscriptKey]*sshTranscriptRead
}

func usesSSH(item domain.Workspace) bool {
	return item.Transport == "ssh" || (item.Locality == "remote" && item.Transport != "wsl")
}

func (s *Server) readSSHTranscript(ctx context.Context, item domain.Workspace, dir string, session domain.BackendSession, turn domain.Turn) sshTranscript {
	// DSH and agy have no Codex transcript. Searching the default Codex
	// directory for their provider IDs would also risk matching another file.
	if session.ProviderSession == "" || (session.Backend != "codex" && session.Backend != "claude") {
		return sshTranscript{}
	}
	key := sshTranscriptKey{
		project: item.ProjectID, workspace: item.ID, device: item.OwnerDeviceID, root: item.RootPath, dir: dir,
		host: item.SSHHost, port: item.SSHPort, user: item.SSHUser, auth: item.SSHAuth, credential: item.SSHCredentialRef,
		password: sha256.Sum256([]byte(item.SSHPassword)), platform: item.Platform, updated: item.UpdatedAt,
		task: session.TaskID, agent: session.AgentID, session: session.ID, provider: session.ProviderSession, backend: session.Backend,
		codexAccount: session.CodexAccountID, claudeAccount: session.ClaudeAccountID, identity: session.IdentityContext,
		turn: turn.ID, terminal: turn.Status.Terminal(),
	}
	return s.sshTranscripts.read(ctx, key, func() sshTranscript {
		runner, closeRunner := workspace.RunnerForOperation(item)
		defer closeRunner()
		return sshTranscriptFromRunner(ctx, runner, dir, session, item)
	})
}

// A cancelled reader never publishes a miss. Other callers can take over
// the load, or stop waiting as soon as their own context ends.
func (c *sshTranscriptCache) read(ctx context.Context, key sshTranscriptKey, load func() sshTranscript) sshTranscript {
	for ctx.Err() == nil {
		c.mu.Lock()
		now := time.Now()
		if entry := c.reads[key]; entry != nil {
			if entry.done != nil {
				done := entry.done
				c.mu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return sshTranscript{}
				}
			}
			if now.Before(entry.expires) {
				c.mu.Unlock()
				return entry.value
			}
		}
		if c.reads == nil {
			c.reads = make(map[sshTranscriptKey]*sshTranscriptRead)
		}
		if len(c.reads) >= 128 {
			for k, entry := range c.reads {
				if entry.done == nil && !now.Before(entry.expires) {
					delete(c.reads, k)
				}
			}
			if len(c.reads) >= 128 {
				c.mu.Unlock()
				return load()
			}
		}
		entry := &sshTranscriptRead{done: make(chan struct{})}
		c.reads[key] = entry
		c.mu.Unlock()

		var value sshTranscript
		loaded := false
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			close(entry.done)
			entry.done = nil
			if !loaded || ctx.Err() != nil {
				delete(c.reads, key)
				return
			}
			entry.value = value
			ttl := runtimeContextCacheTTL
			// The final refresh uses a different key from the running Turn.
			// Keep missing files short-lived even after settlement.
			if key.terminal && value.sample.InputTokens > 0 {
				ttl = time.Minute
			}
			entry.expires = time.Now().Add(ttl)
		}()
		value = load()
		loaded = true
		return value
	}
	return sshTranscript{}
}

func sshTranscriptFromRunner(ctx context.Context, runner workspace.Runner, dir string, session domain.BackendSession, item domain.Workspace) sshTranscript {
	cmd := sessionArtifactCommand(runner, dir, remoteBackendSessionRoot(session, dir), isolatedClaudeSessionRoot(session, item, dir), session.ProviderSession, true)
	result, runErr := runner.Run(ctx, cmd, nil)
	if result.ExitCode != 0 || (runErr != nil && !workspace.IsProcessOutputError(runErr)) {
		return sshTranscript{}
	}
	header, tail, ok := strings.Cut(result.Stdout, "\n")
	size, err := strconv.ParseInt(strings.TrimSpace(header), 10, 64)
	if !ok || err != nil || size < 0 {
		return sshTranscript{}
	}
	value := sshTranscript{size: size, exists: true}
	// The size line was complete before the scanner rejected a later
	// record. Preserve it but never treat a partial tail as current usage.
	if runErr != nil {
		return value
	}
	extract := codexContextSample
	if session.Backend == "claude" {
		extract = claudeContextSample
	}
	scanJSONBytesReverse([]byte(tail), runtimeContextScanLines, func(record map[string]any) bool {
		var found bool
		value.sample, found = extract(record)
		return found
	})
	return value
}
