package workspace

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	ErrAgyLoginUnavailable = errors.New("agy is unavailable on the AHA host")
	ErrAgyLoginStart       = errors.New("agy login did not produce an authorization URL")
	ErrAgyLoginProfile     = errors.New("could not create a private agy login profile")
	ErrAgyLoginClosed      = errors.New("agy login is no longer accepting input")
)

const (
	agyLoginURLTimeout  = 30 * time.Second
	agyLoginStdoutLimit = 64 << 10
)

var (
	ansiEscapePattern = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	httpURLPattern    = regexp.MustCompile(`https?://[^\s\x00-\x1f"'<>]+`)
)

// AgyLoginProcess is an interactive `agy acp --login` run bound to a private
// profile. The CLI prints an authorization URL, waits for the user to paste an
// authorization code or the complete callback URL into stdin, writes the token
// file itself and exits. AHA never performs the OAuth exchange.
type AgyLoginProcess struct {
	dir       string
	tokenPath string
	input     chan string
	cancel    context.CancelFunc
	result    chan agyLoginResult
	done      chan struct{}
	authURL   string

	cleanupOnce sync.Once
}

type agyLoginResult struct {
	result Result
	err    error
}

// StartAgyLogin launches the login CLI and waits until it prints an
// authorization URL. The returned process keeps the CLI alive until Submit or
// Stop is called; callers must always Cleanup after Wait returns.
func StartAgyLogin(binary string, ttl time.Duration) (*AgyLoginProcess, error) {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if strings.TrimSpace(binary) == "" {
		binary = "agy"
	}
	binary = resolveExecutable(binary, localEnvironment(os.Environ(), nil))
	resolved, err := exec.LookPath(binary)
	if err != nil {
		return nil, ErrAgyLoginUnavailable
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return nil, ErrAgyLoginUnavailable
	}

	dir, err := os.MkdirTemp("", "aha-agy-login-")
	if err != nil {
		return nil, ErrAgyLoginProfile
	}
	fail := func(err error) (*AgyLoginProcess, error) {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if err := protectAgyBootstrapDir(dir); err != nil {
		return fail(ErrAgyLoginProfile)
	}
	profileDir := filepath.Join(dir, "profile")
	if err := os.Mkdir(profileDir, 0o700); err != nil {
		return fail(ErrAgyLoginProfile)
	}
	dataDir := filepath.Join(profileDir, "antigravity-cli")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		return fail(ErrAgyLoginProfile)
	}

	ctx, cancel := context.WithTimeout(context.Background(), ttl)
	process := &AgyLoginProcess{
		dir: dir, tokenPath: filepath.Join(dataDir, agyTokenName),
		input: make(chan string, 2), cancel: cancel,
		result: make(chan agyLoginResult, 1), done: make(chan struct{}),
	}
	urlReady := make(chan struct{})
	var urlOnce sync.Once
	args := []string{"acp", "--login"}
	args = append(args, AgyACPArgs(IsWindowsRunner(LocalRunner{}))[1:]...)
	args = append(args, "--gemini-dir", profileDir)
	command := Command{
		Executable: resolved, Args: args, Dir: dir, Input: process.input, KillTree: true,
		OutputLimit: agyLoginStdoutLimit, StdoutLineLimit: agyLoginStdoutLimit,
	}
	go func() {
		defer close(process.done)
		result, runErr := runProcess(ctx, command, agyBootstrapEnvironment(dir), func(line string) {
			if value, ok := extractAgyAuthURL(line); ok {
				urlOnce.Do(func() {
					process.authURL = value
					close(urlReady)
				})
			}
		})
		process.result <- agyLoginResult{result: result, err: runErr}
	}()

	timer := time.NewTimer(agyLoginURLTimeout)
	defer timer.Stop()
	select {
	case <-urlReady:
		return process, nil
	case <-process.done:
		cancel()
		process.Cleanup()
		return nil, ErrAgyLoginStart
	case <-timer.C:
		cancel()
		<-process.done
		process.Cleanup()
		return nil, ErrAgyLoginStart
	}
}

func (p *AgyLoginProcess) AuthURL() string { return p.authURL }

func (p *AgyLoginProcess) TokenPath() string { return p.tokenPath }

// Submit writes one authorization code or callback URL to the CLI followed by
// a newline. The CLI reads only stdin; nothing is logged or returned.
func (p *AgyLoginProcess) Submit(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return ErrAgyLoginClosed
	}
	select {
	case <-p.done:
		return ErrAgyLoginClosed
	default:
	}
	select {
	case p.input <- value + "\n":
		return nil
	case <-p.done:
		return ErrAgyLoginClosed
	}
}

// Wait blocks until the CLI exits. The result carries the exit code; stderr
// and stdout are intentionally not returned to callers.
func (p *AgyLoginProcess) Wait() (Result, error) {
	<-p.done
	value := <-p.result
	return value.result, value.err
}

// Stop terminates the process tree by cancelling its context.
func (p *AgyLoginProcess) Stop() { p.cancel() }

// Cleanup removes the private profile and any token the CLI wrote there.
func (p *AgyLoginProcess) Cleanup() {
	p.cleanupOnce.Do(func() { _ = os.RemoveAll(p.dir) })
}

// extractAgyAuthURL finds the authorization URL in one line of CLI output. It
// tolerates ANSI sequences and surrounding prompt text. Only an HTTPS OAuth
// authorize URL on accounts.google.com (or a Google subdomain) is accepted;
// AHA never builds this URL itself. A broad substring match would let a
// crafted line such as "https://evil.example/authorize?client_id=..." through.
func extractAgyAuthURL(line string) (string, bool) {
	cleaned := ansiEscapePattern.ReplaceAllString(line, "")
	for _, candidate := range httpURLPattern.FindAllString(cleaned, -1) {
		candidate = strings.TrimRight(candidate, ".,;:!?)]}\"'")
		parsed, err := url.Parse(candidate)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if host != "accounts.google.com" && !strings.HasSuffix(host, ".google.com") {
			continue
		}
		if parsed.RawQuery == "" || !oauthAuthorizePath(parsed.Path) {
			continue
		}
		query := parsed.Query()
		if query.Get("client_id") == "" {
			continue
		}
		if query.Get("redirect_uri") == "" && query.Get("response_type") == "" && query.Get("code_challenge") == "" {
			continue
		}
		return candidate, true
	}
	return "", false
}

func oauthAuthorizePath(path string) bool {
	path = strings.ToLower(strings.TrimSuffix(path, "/"))
	if !strings.HasSuffix(path, "/auth") {
		return false
	}
	return strings.Contains(path, "/o/oauth2/") || strings.Contains(path, "/oauth2/")
}
