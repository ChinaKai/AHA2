package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestResolveNativeClaudeSkipsShimsAndUsesExplicitNativeBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launchers")
	}
	shimDir, nativeDir := t.TempDir(), t.TempDir()
	native := filepath.Join(nativeDir, "claude")
	shim := filepath.Join(shimDir, "claude-shim")
	wrapper := filepath.Join(shimDir, "claude")
	marker := filepath.Join(shimDir, "wrapper-executed")
	for filename, source := range map[string]string{
		native: "#!/bin/sh\nprintf '%s\\n' '2.1.337 (Claude Code)'\n",
		shim:   "#!/bin/sh\ntouch \"$CLAUDE_TEST_MARKER\"\nexec claude-share \"$@\"\n",
	} {
		if err := os.WriteFile(filename, []byte(source), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(shim, wrapper); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{shimDir, nativeDir, os.Getenv("PATH")}, ":"))
	t.Setenv("CLAUDE_TEST_MARKER", marker)
	for _, explicit := range []string{"claude", wrapper, native} {
		got, err := ResolveNativeClaude(t.Context(), LocalRunner{}, explicit, "")
		if err != nil || got != native {
			t.Fatalf("resolved %q, want fake native CLI: %v", got, err)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the wrapper ran")
	}
	if _, err := ResolveNativeClaude(t.Context(), noNativeClaudeRunner{}, "claude", ""); !errors.Is(err, ErrNativeClaudeRequired) {
		t.Fatal("missing binary did not report native CLI requirement")
	}
}

type noNativeClaudeRunner struct{}

func (noNativeClaudeRunner) Run(context.Context, Command, LineHandler) (Result, error) {
	return Result{ExitCode: 1}, nil
}

func TestManagedClaudeEnvironmentStripsConflictingCredentials(t *testing.T) {
	env := map[string]string{
		"anthropic_api_key": "fixture-other", "ANTHROPIC_AUTH_TOKEN": "fixture-other",
		"ANTHROPIC_BASE_URL": "https://fixture.invalid", "CLAUDE_CODE_OAUTH_TOKEN": "fixture-other",
		"CLAUDE_CODE_USE_BEDROCK": "1", "AHA2_SCRATCH_DIR": "keep",
	}
	ManagedClaudeEnvironment(env)
	for key, value := range env {
		if key != "AHA2_SCRATCH_DIR" && value != "" {
			t.Fatalf("managed login retained %s", key)
		}
	}
	if env["AHA2_SCRATCH_DIR"] != "keep" {
		t.Fatal("unrelated variable was removed")
	}
}

func TestClaudeProfileUsesPrivateStreamingOnWorkspaceHosts(t *testing.T) {
	for _, fixture := range []struct {
		transport, platform, directory, file string
	}{
		{"wsl", "linux", "/home/user/claude", "/home/user/claude/.credentials.json"},
		{"ssh", "linux", "/srv/tasks/claude", "/srv/tasks/claude/.credentials.json"},
		{"ssh", "windows", `C:\Tasks\claude`, `C:\Tasks\claude\.credentials.json`},
	} {
		t.Run(fixture.transport+"/"+fixture.platform, func(t *testing.T) {
			runner := &claudeProfileTestRunner{platform: fixture.platform}
			item := domain.Workspace{Transport: fixture.transport, Platform: fixture.platform}
			const privateFixture = "test-only-credential"
			profile, err := PrepareClaudeProfile(t.Context(), item, runner, fixture.directory, privateFixture)
			if err != nil {
				t.Fatal(err)
			}
			if err := profile.RemoveCredential(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(runner.commands) != 4 || profile.file != fixture.file {
				t.Fatal("incorrect profile target or lifecycle")
			}
			ensure, write := runner.commands[0], runner.commands[1]
			if write.Input == nil || write.Stdin != privateFixture || strings.Contains(strings.Join(write.Args, " "), privateFixture) {
				t.Fatal("credential must be sent on the private input channel")
			}
			if fixture.platform == "windows" {
				for _, cmd := range runner.commands[1:] {
					script := strings.Join(cmd.Args, " ")
					if strings.Contains(script, "CreationTime") || !strings.Contains(script, "queryfileid") {
						t.Fatal("Windows receipt needs stable file identity")
					}
				}
				if ensure.Executable != "powershell.exe" || !strings.Contains(strings.Join(ensure.Args, " "), "SetAccessRuleProtection") {
					t.Fatal("missing current-user directory ACL")
				}
			} else if !strings.Contains(strings.Join(write.Args, " "), "chmod 600") {
				t.Fatal("missing owner-only POSIX mode")
			}
			for _, command := range runner.commands[2:] {
				if command.Stdin != "" {
					t.Fatal("credential content was sent during cleanup")
				}
			}
		})
	}
}

type claudeProfileTestRunner struct {
	platform string
	commands []Command
}

func (r *claudeProfileTestRunner) DetectedPlatform() string { return r.platform }
func (*claudeProfileTestRunner) StreamsInput() bool         { return true }
func (r *claudeProfileTestRunner) Run(_ context.Context, command Command, _ LineHandler) (Result, error) {
	r.commands = append(r.commands, command)
	if command.Input != nil {
		return Result{Stdout: "123:45"}, nil
	}
	return Result{}, nil
}

func TestClaudeProfileRemoteOwnershipOnLoopback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exercise POSIX transport script")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dir := filepath.Join(root, "isolated task")
	// Use the real remote command path on a local shell without opening SSH.
	prepare := func() (ClaudeProfile, error) {
		return PrepareClaudeProfile(t.Context(), domain.Workspace{Transport: "ssh", Platform: "linux"}, LocalRunner{}, dir, "synthetic-marker")
	}
	p, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := p.ReadCredential(t.Context(), 1024); err != nil || raw != "synthetic-marker" {
		t.Fatal("private read failed")
	}
	if _, err := prepare(); err == nil {
		t.Fatal("claimed existing profile")
	}
	if err := p.RemoveCredential(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err = prepare()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if _, err = p.ReadCredential(t.Context(), 1024); err == nil {
		t.Fatal("read host login")
	}
	if p.RemoveCredential(t.Context()) == nil {
		t.Fatal("removed active host profile")
	}
	if _, err := os.Stat(p.file); err != nil {
		t.Fatal("lost active login")
	}
}

func TestClaudeProfileAtomicSaveOnLoopback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX execution-host commands")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dir := filepath.Join(root, "task")
	prepare := func() ClaudeProfile {
		t.Helper()
		p, err := PrepareClaudeProfile(t.Context(), domain.Workspace{Transport: "ssh", Platform: "linux"}, LocalRunner{}, dir, "original")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	replace := func(p ClaudeProfile, marker string) {
		t.Helper()
		if os.WriteFile(p.file+".new", []byte(marker), 0600) != nil || os.Rename(p.file+".new", p.file) != nil {
			t.Fatal("atomic fixture")
		}
	}
	p := prepare()
	replace(p, "renewal")
	if err := p.VerifyOutput(t.Context(), 1024, func(data string, replaced bool) error {
		if !replaced || data != "renewal" {
			t.Fatal("unobserved replacement")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveCredential(t.Context()); err != nil {
		t.Fatal(err)
	}
	next := prepare()
	replace(next, "other")
	if err := next.VerifyOutput(t.Context(), 1024, func(string, bool) error { return ErrClaudeProfileOwnership }); err == nil {
		t.Fatal("ignored rejection")
	}
	if next.RemoveCredential(t.Context()) == nil {
		t.Fatal("removed unrelated file")
	}
	if raw, _ := os.ReadFile(next.file); string(raw) != "other" {
		t.Fatal("lost original file")
	}
}

func TestClaudeProfileConcurrentInPlaceChange(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	p, err := PrepareClaudeProfile(t.Context(), domain.Workspace{Transport: "native"}, LocalRunner{}, filepath.Join(home, "isolated"), "issued")
	if err != nil {
		t.Fatal(err)
	}
	err = p.VerifyOutput(t.Context(), 1024, func(value string, replaced bool) error {
		if value != "issued" || replaced {
			t.Fatal("unexpected initial state")
		}
		return os.WriteFile(p.file, []byte("unrelated"), 0600)
	})
	if !errors.Is(err, ErrClaudeProfileOwnership) {
		t.Fatal("concurrent change accepted")
	}
	_ = p.RemoveCredential(t.Context())
	if b, _ := os.ReadFile(p.file); string(b) != "unrelated" {
		t.Fatal("deleted concurrent update")
	}
}
