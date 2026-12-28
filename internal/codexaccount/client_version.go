package codexaccount

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// fallbackCodexClientVersion is sent only while no probe of the local codex
// binary has ever succeeded. OpenAI gates the model catalog by client_version,
// so a stale value hides newly released models.
const fallbackCodexClientVersion = "0.146.0"

const (
	// codexVersionProbeTimeout bounds one `codex --version`. A cold npm shim on
	// Windows (cmd.exe -> node) can take a few seconds to start.
	codexVersionProbeTimeout = 5 * time.Second
	// codexVersionProbeTTL only merges the probes of one refresh round (several
	// accounts, or usage + models + token refresh of one account). It is kept
	// short so that clicking refresh right after upgrading codex sees the new
	// version.
	codexVersionProbeTTL    = 2 * time.Second
	codexVersionOutputLimit = 64 << 10
)

// codexVersionDetector reports the version printed by `<binary> --version`.
type codexVersionDetector func(ctx context.Context, binary string) (string, error)

var (
	labelledCodexVersion = regexp.MustCompile(`^codex-cli\s+v?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.\-+]*)?)$`)
	bareCodexVersion     = regexp.MustCompile(`^v?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.\-+]*)?)$`)
)

// parseCodexVersion extracts the version from `codex --version` output. A
// line that is exactly "codex-cli X.Y.Z" wins; otherwise only a line that is
// nothing but a version is accepted. Both are whole-line matches, so an
// update notice such as "WARNING: codex-cli 0.180.0 is available" or other
// error text is never taken as the installed version.
func parseCodexVersion(output string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	for _, line := range lines {
		if match := labelledCodexVersion.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			return match[1], true
		}
	}
	for _, line := range lines {
		if match := bareCodexVersion.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			return match[1], true
		}
	}
	return "", false
}

// detectCodexClientVersion runs the binary through the same local runner that
// starts Codex Turns: it searches the user-level bin directories (including
// %APPDATA%\npm on Windows, where npm puts codex.cmd) that a service or tray
// process does not inherit, and kills the whole process tree (cmd.exe and its
// node child) on timeout.
func detectCodexClientVersion(ctx context.Context, binary string) (string, error) {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		binary = "codex"
	}
	result, err := (workspace.LocalRunner{}).Run(ctx, workspace.Command{
		Executable: binary,
		Args:       []string{"--version"},
		Env:        map[string]string{"AHA2_AGENT_API_TOKEN": "", "AHA2_AGENT_API_URL": ""},
		Timeout:    codexVersionProbeTimeout, KillTree: true, HiddenConsole: true,
		OutputLimit: codexVersionOutputLimit, StdoutLineLimit: codexVersionOutputLimit,
	}, nil)
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("%s --version exited with %d", binary, result.ExitCode)
	}
	if version, ok := parseCodexVersion(result.Stdout); ok {
		return version, nil
	}
	if version, ok := parseCodexVersion(result.Stderr); ok {
		return version, nil
	}
	return "", errors.New("codex --version printed no version")
}

// currentClientVersion returns the codex version to send to OpenAI. Once the
// previous probe is older than the TTL it probes the local binary again, so an
// upgraded codex takes effect without restarting AHA. Callers share one
// running probe (singleflight); the lock is released before codex runs, and a
// caller whose ctx ends stops waiting and gets the last known version. The
// probe itself runs on the Manager context, so one caller's cancellation does
// not fail it for the others. A failed probe keeps the last known version; the
// fallback is used only while no probe has ever succeeded.
func (m *Manager) currentClientVersion(ctx context.Context) string {
	m.versionMu.Lock()
	if !m.versionCheckedAt.IsZero() && m.now().Sub(m.versionCheckedAt) < codexVersionProbeTTL {
		version := m.knownClientVersionLocked()
		m.versionMu.Unlock()
		return version
	}
	done := m.versionProbe
	if done == nil {
		done = make(chan struct{})
		m.versionProbe = done
		go m.runVersionProbe(done)
	}
	m.versionMu.Unlock()

	select {
	case <-done:
	case <-ctx.Done():
	}
	m.versionMu.Lock()
	defer m.versionMu.Unlock()
	return m.knownClientVersionLocked()
}

func (m *Manager) runVersionProbe(done chan struct{}) {
	base := m.ctx
	if base == nil {
		base = context.Background()
	}
	detect := m.detectVersion
	if detect == nil {
		detect = detectCodexClientVersion
	}
	version, err := detect(base, m.codexBinary)
	version = strings.TrimSpace(version)

	m.versionMu.Lock()
	defer m.versionMu.Unlock()
	switch {
	case base.Err() != nil:
		// AHA is shutting down: whatever the probe returned, leave the
		// cache and its check time alone. Waiters are still released below.
	case err == nil && version != "":
		m.clientVersion = version
		m.versionCheckedAt = m.now()
	default:
		// A real failure counts as a check but keeps the last known version.
		m.versionCheckedAt = m.now()
	}
	m.versionProbe = nil
	close(done)
}

func (m *Manager) knownClientVersionLocked() string {
	if m.clientVersion == "" {
		return fallbackCodexClientVersion
	}
	return m.clientVersion
}

func (m *Manager) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}
