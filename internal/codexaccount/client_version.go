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
	labelledCodexVersion = regexp.MustCompile(`(?i)\bcodex(?:-cli)?\s+v?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.\-+]*)?)(?:\s|$)`)
	bareCodexVersion     = regexp.MustCompile(`^v?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.\-+]*)?)$`)
)

// parseCodexVersion extracts the version from `codex --version` output. A
// "codex-cli X.Y.Z" line wins; otherwise only a line that is nothing but a
// version is accepted, so warnings or error text are never taken as the
// version.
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
		Timeout:    codexVersionProbeTimeout, KillTree: true,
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

// currentClientVersion returns the codex version to send to OpenAI. It probes
// the local binary again once the previous probe is older than the TTL, so an
// upgraded codex takes effect without restarting AHA. Concurrent callers wait
// for the same probe; versionProbeMu guards every read and write of the
// cached version. A failed probe keeps the last known version; the
// fallback is used only while no probe has ever succeeded.
func (m *Manager) currentClientVersion(ctx context.Context) string {
	m.versionProbeMu.Lock()
	defer m.versionProbeMu.Unlock()
	now := m.now()
	if m.versionCheckedAt.IsZero() || now.Sub(m.versionCheckedAt) >= codexVersionProbeTTL {
		detect := m.detectVersion
		if detect == nil {
			detect = detectCodexClientVersion
		}
		version, err := detect(ctx, m.codexBinary)
		version = strings.TrimSpace(version)
		switch {
		case err == nil && version != "":
			m.clientVersion = version
			m.versionCheckedAt = m.now()
		case ctx.Err() == nil:
			// The caller's own cancellation says nothing about the binary;
			// only a real failure counts as a check.
			m.versionCheckedAt = m.now()
		}
	}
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
