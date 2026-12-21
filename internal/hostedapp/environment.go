package hostedapp

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

var ErrEnvironment = errors.New("app_environment")
var ErrLegacy = errors.New("app_legacy")

// Endpoint contains only a fixed local socket selector or an enumerated
// distribution. Neither paths nor command arguments come from the HTTP client.
type Endpoint struct {
	Kind         string `json:"kind"`
	Distribution string `json:"distribution,omitempty"`
	Engine       string `json:"engine"`
}
type Environment struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	Platform string `json:"platform,omitempty"`
	Problem  string `json:"problem,omitempty"`
	target   Endpoint
}

func (e Endpoint) name() string {
	switch e.Kind {
	case "wsl":
		return "WSL · " + e.Distribution
	case "desktop", "pipe":
		return "Docker Desktop"
	case "mac":
		return "macOS · Docker Desktop"
	case "rootless":
		return "Linux · rootless"
	case "unix":
		if runtime.GOOS == "darwin" {
			return "macOS"
		}
		return "Linux"
	}
	return ""
}

func distroName(s string) bool {
	return s != "" && len(s) <= 512 && utf8.ValidString(s) && !strings.HasPrefix(s, "-") && !strings.ContainsAny(s, `/\":`) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func localHost(e Endpoint) (string, bool) {
	if e.Kind == "wsl" {
		return "unix:///var/run/docker.sock", runtime.GOOS == "windows" && distroName(e.Distribution)
	}
	if e.Distribution != "" {
		return "", false
	}
	switch e.Kind {
	case "unix":
		return "unix:///var/run/docker.sock", runtime.GOOS == "linux" || runtime.GOOS == "darwin"
	case "mac":
		home, err := os.UserHomeDir()
		return "unix://" + filepath.Join(home, ".docker/run/docker.sock"), runtime.GOOS == "darwin" && err == nil && filepath.IsAbs(home)
	case "rootless":
		return "unix:///run/user/" + strconv.Itoa(os.Getuid()) + "/docker.sock", runtime.GOOS == "linux"
	case "desktop":
		return "npipe:////./pipe/dockerDesktopLinuxEngine", runtime.GOOS == "windows"
	case "pipe":
		return "npipe:////./pipe/docker_engine", runtime.GOOS == "windows"
	}
	return "", false
}

func wslCommand(ctx context.Context, args ...string) (*exec.Cmd, error) {
	root := os.Getenv("SystemRoot")
	if !filepath.IsAbs(root) {
		return nil, ErrWSL
	}
	cmd := exec.CommandContext(ctx, filepath.Join(root, "System32", "wsl.exe"), args...)
	cmd.Env = []string{"SystemRoot=" + root}
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}

func distros(raw []byte) []Endpoint {
	text := string(raw)
	if len(raw) >= 2 && (raw[1] == 0 || binary.LittleEndian.Uint16(raw) == 0xfeff || strings.IndexByte(text, 0) >= 0) {
		var words []uint16
		for len(raw) >= 2 {
			words = append(words, binary.LittleEndian.Uint16(raw))
			raw = raw[2:]
		}
		text = string(utf16.Decode(words))
	}
	var out []Endpoint
	for _, line := range strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n") {
		name := strings.TrimSpace(line)
		if distroName(name) && !strings.EqualFold(name, "docker-desktop") && !strings.EqualFold(name, "docker-desktop-data") {
			out = append(out, Endpoint{Kind: "wsl", Distribution: name})
		}
	}
	return out
}

// Running distributions can be listed without booting their guests. Never
// fall back to invoking Docker in all distributions if enumeration fails.
func runningWSL(ctx context.Context) (map[string]bool, error) {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd, err := wslCommand(c, "--list", "--running", "--quiet")
	if err != nil {
		return nil, err
	}
	b, err := cmd.Output()
	if c.Err() != nil {
		return nil, ErrTimeout
	}
	if err != nil {
		return nil, ErrWSL
	}
	out := map[string]bool{}
	for _, d := range distros(b) {
		out[strings.ToLower(d.Distribution)] = true
	}
	return out, nil
}

func (s *Status) skipSleeping(target Endpoint, running func() (map[string]bool, error)) bool {
	if target.Kind != "wsl" {
		return false
	}
	names, err := running()
	if err != nil {
		s.State, s.Problem = "error", err.Error()
		return true
	}
	if !names[strings.ToLower(target.Distribution)] {
		s.State = "sleeping"
		return true
	}
	return false
}

func candidates(ctx context.Context) ([]Endpoint, error) {
	switch runtime.GOOS {
	case "windows":
		out := []Endpoint{{Kind: "desktop"}, {Kind: "pipe"}}
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		cmd, err := wslCommand(c, "--list", "--quiet")
		if err != nil {
			return out, err
		}
		b, err := cmd.Output()
		if err != nil {
			return out, ErrWSL
		}
		return append(out, distros(b)...), nil
	case "darwin":
		return []Endpoint{{Kind: "mac"}, {Kind: "unix"}}, nil
	case "linux":
		out := []Endpoint{{Kind: "unix"}}
		if host, _ := localHost(Endpoint{Kind: "rootless"}); socketExists(host) {
			out = append(out, Endpoint{Kind: "rootless"})
		}
		return out, nil
	}
	return nil, ErrDocker
}

func socketExists(host string) bool {
	stat, err := os.Stat(strings.TrimPrefix(host, "unix://"))
	return err == nil && stat.Mode()&os.ModeSocket != 0
}

func digest(s string) string {
	hash := sha256.Sum256([]byte(s))
	return hex.EncodeToString(hash[:])
}

// Only explicit discovery/start may give a sleeping distribution time to
// boot. An unavailable snapshot leaves the normal short probe in effect.
func (e Endpoint) sleepingWSL(running func() (map[string]bool, error)) bool {
	if e.Kind != "wsl" || !distroName(e.Distribution) {
		return false
	}
	names, err := running()
	return err == nil && !names[strings.ToLower(e.Distribution)]
}

const coldWSLTimeout = 35 * time.Second

// The first docker info may itself be booting WSL. Give that child one
// uninterrupted deadline. After it exits, only a missing/refusing local
// Docker socket is evidence to wait for daemon startup. Never return stderr.
func waitWSLInfo(ctx context.Context, probe func(context.Context) ([]byte, error)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, coldWSLTimeout)
	defer cancel()
	delays := [...]time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second}
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return "", ErrTimeout
		}
		out, err := probe(ctx)
		if ctx.Err() != nil {
			return "", ErrTimeout
		}
		if err == nil {
			return strings.TrimSpace(string(out)), nil
		}
		exit, ok := err.(*exec.ExitError)
		if !ok || attempt == len(delays) {
			return "", ErrWSL
		}
		const dial = "dial unix /var/run/docker.sock: connect: "
		detail := string(exit.Stderr)
		if !strings.Contains(detail, dial+"no such file or directory") && !strings.Contains(detail, dial+"connection refused") {
			return "", ErrWSL
		}
		select {
		case <-ctx.Done():
			return "", ErrTimeout
		case <-time.After(delays[attempt]):
		}
	}
}

func (d Docker) identify(ctx context.Context, cold bool) (Endpoint, string, error) {
	args := []string{"info", "--format", "{{.ID}} {{.OSType}} {{.Architecture}}"}
	var info string
	var err error
	if cold && d.target.Kind == "wsl" {
		info, err = waitWSLInfo(ctx, func(ctx context.Context) ([]byte, error) {
			cmd, err := d.command(ctx, args...)
			if err != nil {
				return nil, err
			}
			return cmd.Output()
		})
	} else {
		info, err = d.short(ctx, args...)
	}
	if err != nil {
		return Endpoint{}, "", err
	}
	parts := strings.Fields(info)
	if len(parts) != 3 || parts[0] == "<no" || parts[0] == "<nil>" {
		return Endpoint{}, "", ErrDocker
	}
	arch := parts[2]
	switch arch {
	case "x86_64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	}
	e := d.target
	e.Engine = digest(parts[0])
	return e, parts[1] + "/" + arch, nil
}

func supports(platform, template string) bool {
	return platform == "linux/amd64" && (template == "editor" || template == "wechat") || platform == "linux/arm64" && template == "editor"
}

// Only the explicit create/recovery dialog enumerates and probes distributions.
func (m *Manager) Environments(ctx context.Context) []Environment {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	all, err := candidates(ctx)
	running := sync.OnceValues(func() (map[string]bool, error) { return runningWSL(ctx) })
	results := make([]Environment, len(all))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 3)
	for j, c := range all {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			e, platform, problem := (Docker{c}).identify(ctx, c.sleepingWSL(running))
			r := Environment{Name: c.name(), Platform: platform, target: e}
			if problem != nil {
				r.Problem = problem.Error()
			} else if !supports(platform, "editor") {
				r.Problem = ErrArch.Error()
			} else {
				r.ID = digest(e.Kind + "\x00" + e.Distribution + "\x00" + e.Engine)
			}
			results[j] = r
		})
	}
	wg.Wait()
	if err != nil {
		results = append(results, Environment{Name: "WSL", Problem: err.Error()})
	}
	return m.remember(results)
}

func (m *Manager) remember(results []Environment) []Environment {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Windows may offer both Desktop pipes. A failed alias is not a
	// second unavailable engine when its other pipe is healthy.
	desktopReady := false
	for _, r := range results {
		if r.Name == "Docker Desktop" && r.ID != "" {
			desktopReady = true
		}
	}
	seen := map[string]bool{}
	out := []Environment{}
	m.targets = map[string]Endpoint{}
	for _, r := range results {
		if r.Name == "Docker Desktop" && r.Problem != "" {
			if desktopReady || seen["desktop-error"] {
				continue
			}
			seen["desktop-error"] = true
		}
		if r.target.Engine != "" {
			if seen[r.target.Engine] {
				continue
			}
			seen[r.target.Engine] = true
		}
		if r.ID != "" {
			m.targets[r.ID] = r.target
		}
		out = append(out, r)
	}
	return out
}

func (m *Manager) selectTarget(ctx context.Context, id, template string) (Endpoint, error) {
	m.mu.Lock()
	target, ok := m.targets[id]
	m.mu.Unlock()
	if !ok {
		return Endpoint{}, ErrEnvironment
	}
	e, platform, err := (Docker{target}).identify(ctx, false)
	if err != nil {
		return Endpoint{}, err
	}
	if e.Engine != target.Engine {
		return Endpoint{}, ErrEnvironment
	}
	if !supports(platform, template) {
		return Endpoint{}, ErrArch
	}
	return e, nil
}

func (d Docker) checkVolume(ctx context.Context, i Instance) error {
	metadata, err := d.short(ctx, "volume", "inspect", "--format", `{{index .Labels "io.aha2.hosted-app"}} {{.Driver}} {{if .Options}}1{{else}}0{{end}}`, volume(i))
	if err == ErrTimeout || ctx.Err() != nil {
		return ErrTimeout
	}
	if err != nil || metadata != identity(i)+" local 0" {
		return ErrConflict
	}
	return nil
}

func (m *Manager) resolve(ctx context.Context, r record) (Runtime, error) {
	return m.resolveEngine(ctx, r, false)
}

func (m *Manager) resolveEngine(ctx context.Context, r record, cold bool) (Runtime, error) {
	if _, ok := m.runtime.(Docker); !ok {
		return m.runtime, nil
	}
	if r.Target.Engine == "" {
		return nil, ErrLegacy
	}
	d := Docker{r.Target}
	e, platform, err := d.identify(ctx, cold)
	if err != nil {
		return nil, err
	}
	if e.Engine != r.Target.Engine {
		return nil, ErrEnvironment
	}
	if !supports(platform, r.Template) {
		return nil, ErrArch
	}
	if r.Prepared {
		if err := d.checkVolume(ctx, r.Instance); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Explicit recovery never creates a volume. Legacy records without positive
// evidence of a fresh, untouched instance must prove ownership on the target.
func (m *Manager) Bind(ctx context.Context, owner, id, selection string) error {
	r, s, err := m.lockRecord(ctx, owner, id, lifecycleChange)
	if err != nil {
		return err
	}
	defer s.unlockInstance()
	target, err := m.selectTarget(ctx, selection, r.Template)
	if err != nil {
		return err
	}
	if r.Target.Engine != "" && target.Engine != r.Target.Engine {
		return ErrEnvironment
	}
	d := Docker{target}
	cid, _, err := d.container(ctx, r.Instance)
	if err != nil {
		return err
	}
	if r.Prepared || !r.Unstarted || cid != "" {
		if err = d.checkVolume(ctx, r.Instance); err != nil {
			return err
		}
		r.Prepared = true
		r.Unstarted = false
	}
	r.Target = target
	return m.save(r)
}
