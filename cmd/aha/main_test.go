package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/store"
)

func TestAttachmentMaterializeServeLimit(t *testing.T) {
	for _, test := range []struct {
		args []string
		want int64
	}{
		{nil, 64 << 20},
		{[]string{"--attachment-materialize-max-mib=1"}, 1 << 20},
		{[]string{"--attachment-materialize-max-mib=200"}, 200 << 20},
		{[]string{"--attachment-materialize-max-mib=0"}, 0},
		{[]string{"--attachment-materialize-max-mib=201"}, 0},
	} {
		options, err := parseServeOptions("test", test.args)
		if test.want == 0 && err == nil || test.want != 0 && (err != nil || options.attachmentMaxBytes != test.want) {
			t.Fatalf("args=%v: size=%d err=%v want=%d", test.args, options.attachmentMaxBytes, err, test.want)
		}
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	previous, existed := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, previous)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func TestParseCommandRoutesServeAndWindowsService(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args        []string
		command     string
		commandArgs []string
		errorText   string
	}{
		{command: "serve"},
		{args: []string{"--listen", "127.0.0.1:9000"}, command: "serve", commandArgs: []string{"--listen", "127.0.0.1:9000"}},
		{args: []string{"serve", "--data-dir", "data"}, command: "serve", commandArgs: []string{"--data-dir", "data"}},
		{args: []string{"service", "run", "--listen", "127.0.0.1:8766"}, command: "service-run", commandArgs: []string{"--listen", "127.0.0.1:8766"}},
		{args: []string{"version"}, command: "version"},
		{args: []string{"local-ingest-secret", "--data-dir", "data"}, command: "local-ingest-secret", commandArgs: []string{"--data-dir", "data"}},
		{args: []string{"import-aha1-knowledge", "--source", "legacy"}, command: "import-aha1-knowledge", commandArgs: []string{"--source", "legacy"}},
		{args: []string{"agent-proxy", "--stdio", "--protocol", "1"}, command: "agent-proxy", commandArgs: []string{"--stdio", "--protocol", "1"}},
		{args: []string{"db", "compact", "--json"}, command: "db", commandArgs: []string{"compact", "--json"}},
		{args: []string{"service"}, errorText: "aha2 service run"},
		{args: []string{"service", "stop"}, errorText: "aha2 service run"},
		{args: []string{"unknown"}, errorText: "unknown command"},
	}
	for _, test := range tests {
		command, args, err := parseCommand(test.args)
		if test.errorText != "" {
			if err == nil || !strings.Contains(err.Error(), test.errorText) {
				t.Errorf("parseCommand(%q) error=%v", test.args, err)
			}
			continue
		}
		if err != nil || command != test.command || strings.Join(args, "\x00") != strings.Join(test.commandArgs, "\x00") {
			t.Errorf("parseCommand(%q) = %q, %q, %v", test.args, command, args, err)
		}
	}
}

func TestParseImportAHA1KnowledgeOptionsIsDryRunByDefault(t *testing.T) {
	t.Setenv("AHA2_DATA_DIR", "")
	options, err := parseImportAHA1Options([]string{"--source", `E:\AHA\.aha\knowledge`, "--project-map", "old=project-new"})
	if err != nil {
		t.Fatal(err)
	}
	if options.apply || options.confirmServiceStopped || options.dataDir != ".data" || options.projectMap["old"] != "project-new" {
		t.Fatalf("options=%#v", options)
	}
	if _, err := parseImportAHA1Options([]string{"--source", "legacy", "--apply"}); err == nil || !strings.Contains(err.Error(), "confirm-service-stopped") {
		t.Fatalf("unsafe apply was accepted: %v", err)
	}
}

func TestBackupAHA2KnowledgeDataCreatesConsistentCopy(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	backup, err := backupAHA2KnowledgeData(dataDir, time.Date(2026, 9, 7, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	copy, err := store.Open(ctx, filepath.Join(backup, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	copy.Close()
}

func TestParseServiceRunOptions(t *testing.T) {
	t.Setenv("AHA2_LISTEN", "")
	t.Setenv("AHA2_DATA_DIR", "")
	options, err := parseServeOptions("aha2 service run", []string{
		"--listen", "127.0.0.1:8766", "--data-dir", `C:\AHA2\data`, "--secure-cookie",
		"--agent-api-url", "https://aha.example.test", "--codex-bin", "codex.exe",
		"--claude-bin", "claude.exe", "--dsh-bin", "dsh.cmd", "--local-owner-ingest",
	})
	if err != nil {
		t.Fatal(err)
	}
	if options.listen != "127.0.0.1:8766" || options.dataDir != `C:\AHA2\data` || !options.secureCookie ||
		options.agentAPIURL != "https://aha.example.test" || options.codexBinary != "codex.exe" ||
		options.claudeBinary != "claude.exe" || options.dshBinary != "dsh.cmd" || !options.localOwnerIngest {
		t.Fatalf("service options=%#v", options)
	}
	if _, err := parseServeOptions("aha2 service run", []string{"--listen", "127.0.0.1:8766", "extra"}); err == nil || !strings.Contains(err.Error(), "unexpected arguments") {
		t.Fatalf("unexpected positional argument error=%v", err)
	}
}

func TestKnowledgeVaultRuntimeReadDefaultsOnAndCanBeDisabled(t *testing.T) {
	unsetEnv(t, "AHA2_KNOWLEDGE_VAULT_RUNTIME_READ")
	unsetEnv(t, "AHA2_LISTEN")
	unsetEnv(t, "AHA2_DATA_DIR")
	options, err := parseServeOptions("aha2 serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !options.knowledgeVaultRuntimeRead {
		t.Fatal("runtime read gate must default to true")
	}
	options, err = parseServeOptions("aha2 serve", []string{"--knowledge-vault-runtime-read=false"})
	if err != nil {
		t.Fatal(err)
	}
	if options.knowledgeVaultRuntimeRead {
		t.Fatal("explicit --knowledge-vault-runtime-read=false was ignored")
	}
	t.Setenv("AHA2_KNOWLEDGE_VAULT_RUNTIME_READ", "false")
	options, err = parseServeOptions("aha2 serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	if options.knowledgeVaultRuntimeRead {
		t.Fatal("AHA2_KNOWLEDGE_VAULT_RUNTIME_READ=false was ignored")
	}
	// A non-truthy rollback word must fail closed, not leave the default on.
	t.Setenv("AHA2_KNOWLEDGE_VAULT_RUNTIME_READ", "off")
	options, err = parseServeOptions("aha2 serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	if options.knowledgeVaultRuntimeRead {
		t.Fatal("AHA2_KNOWLEDGE_VAULT_RUNTIME_READ=off left the switch on")
	}
}

func TestKnowledgeVaultRuntimeWriteDefaultsOnAndIsIndependent(t *testing.T) {
	unsetEnv(t, "AHA2_KNOWLEDGE_VAULT_RUNTIME_WRITE")
	unsetEnv(t, "AHA2_KNOWLEDGE_VAULT_RUNTIME_READ")
	unsetEnv(t, "AHA2_LISTEN")
	unsetEnv(t, "AHA2_DATA_DIR")
	options, err := parseServeOptions("aha2 serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !options.knowledgeVaultRuntimeWrite {
		t.Fatal("runtime write gate must default to true")
	}
	options, err = parseServeOptions("aha2 serve", []string{"--knowledge-vault-runtime-write=false"})
	if err != nil {
		t.Fatal(err)
	}
	if options.knowledgeVaultRuntimeWrite {
		t.Fatal("explicit --knowledge-vault-runtime-write=false was ignored")
	}

	// Turning runtime reads off must not turn the independent write gate off.
	t.Setenv("AHA2_KNOWLEDGE_VAULT_RUNTIME_READ", "false")
	t.Setenv("AHA2_KNOWLEDGE_VAULT_RUNTIME_WRITE", "")
	options, err = parseServeOptions("aha2 serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	if options.knowledgeVaultRuntimeRead || !options.knowledgeVaultRuntimeWrite {
		t.Fatalf("runtime gates are not independent: read=%v write=%v", options.knowledgeVaultRuntimeRead, options.knowledgeVaultRuntimeWrite)
	}

	// And turning the write gate off must not turn runtime reads off.
	t.Setenv("AHA2_KNOWLEDGE_VAULT_RUNTIME_READ", "")
	t.Setenv("AHA2_KNOWLEDGE_VAULT_RUNTIME_WRITE", "false")
	options, err = parseServeOptions("aha2 serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !options.knowledgeVaultRuntimeRead || options.knowledgeVaultRuntimeWrite {
		t.Fatalf("runtime gates are not independent: read=%v write=%v", options.knowledgeVaultRuntimeRead, options.knowledgeVaultRuntimeWrite)
	}
}

// Live inbox delivery is always on. The old flags and environment variables are
// still accepted so existing service definitions keep starting, but they are
// reported as deprecated and cannot select any behavior.
func TestDeprecatedLiveInputSettingsAreNoOps(t *testing.T) {
	t.Setenv("AHA2_CLAUDE_STREAM_INPUT", "")
	t.Setenv("AHA2_CODEX_STREAM_INPUT", "")
	options, err := parseServeOptions("aha2 serve", []string{
		"--claude-stream-input", "--codex-stream-input",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--claude-stream-input", "--codex-stream-input",
		"AHA2_CLAUDE_STREAM_INPUT", "AHA2_CODEX_STREAM_INPUT",
	}
	if strings.Join(options.deprecatedLiveInput, ",") != strings.Join(want, ",") {
		t.Fatalf("deprecated live input settings = %#v, want %#v", options.deprecatedLiveInput, want)
	}
}

func nextServiceStatus(t *testing.T, statuses <-chan serviceStatus) serviceStatus {
	t.Helper()
	select {
	case status := <-statuses:
		return status
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for service status")
		return serviceStatus{}
	}
}

func TestServiceLifecycleReportsStatesAndStopsGracefully(t *testing.T) {
	for _, control := range []serviceControl{serviceStop, serviceShutdown} {
		control := control
		t.Run(map[serviceControl]string{serviceStop: "stop", serviceShutdown: "shutdown"}[control], func(t *testing.T) {
			controls := make(chan serviceControl, 1)
			statuses := make(chan serviceStatus, 8)
			cancelled := make(chan struct{})
			finished := make(chan error, 1)
			go func() {
				finished <- runServiceLifecycle(context.Background(), func(ctx context.Context, ready func()) error {
					ready()
					<-ctx.Done()
					close(cancelled)
					return ctx.Err()
				}, controls, statuses)
			}()
			if status := nextServiceStatus(t, statuses); status.state != serviceStartPending || status.waitHint == 0 {
				t.Fatalf("start status=%#v", status)
			}
			if status := nextServiceStatus(t, statuses); status.state != serviceRunning || !status.acceptStop || !status.acceptDown {
				t.Fatalf("running status=%#v", status)
			}
			controls <- serviceInterrogate
			if status := nextServiceStatus(t, statuses); status.state != serviceRunning {
				t.Fatalf("interrogate status=%#v", status)
			}
			controls <- control
			if status := nextServiceStatus(t, statuses); status.state != serviceStopPending || status.waitHint == 0 {
				t.Fatalf("stop pending status=%#v", status)
			}
			if status := nextServiceStatus(t, statuses); status.state != serviceStopped {
				t.Fatalf("stopped status=%#v", status)
			}
			select {
			case <-cancelled:
			case <-time.After(2 * time.Second):
				t.Fatal("service run context was not cancelled")
			}
			if err := <-finished; err != nil {
				t.Fatalf("graceful service stop error=%v", err)
			}
		})
	}
}

func TestServiceLifecycleReportsStartupFailure(t *testing.T) {
	want := errors.New("listen failed")
	statuses := make(chan serviceStatus, 4)
	finished := make(chan error, 1)
	go func() {
		finished <- runServiceLifecycle(context.Background(), func(context.Context, func()) error {
			return want
		}, make(chan serviceControl), statuses)
	}()
	if status := nextServiceStatus(t, statuses); status.state != serviceStartPending {
		t.Fatalf("start status=%#v", status)
	}
	if status := nextServiceStatus(t, statuses); status.state != serviceStopped {
		t.Fatalf("stopped status=%#v", status)
	}
	if err := <-finished; !errors.Is(err, want) {
		t.Fatalf("startup error=%v", err)
	}
}

func TestServiceLifecycleCanStopWhileStarting(t *testing.T) {
	controls := make(chan serviceControl, 1)
	statuses := make(chan serviceStatus, 4)
	finished := make(chan error, 1)
	go func() {
		finished <- runServiceLifecycle(context.Background(), func(ctx context.Context, _ func()) error {
			<-ctx.Done()
			return ctx.Err()
		}, controls, statuses)
	}()
	if status := nextServiceStatus(t, statuses); status.state != serviceStartPending {
		t.Fatalf("start status=%#v", status)
	}
	controls <- serviceStop
	if status := nextServiceStatus(t, statuses); status.state != serviceStopPending {
		t.Fatalf("stop pending status=%#v", status)
	}
	if status := nextServiceStatus(t, statuses); status.state != serviceStopped {
		t.Fatalf("stopped status=%#v", status)
	}
	if err := <-finished; err != nil {
		t.Fatalf("startup stop error=%v", err)
	}
}

func TestResolveAgentAPIURL(t *testing.T) {
	tests := []struct {
		listen, configured, expected string
	}{
		{"0.0.0.0:8766", "", "http://127.0.0.1:8766"},
		{"[::]:9000", "", "http://127.0.0.1:9000"},
		{"127.0.0.1:7000", "", "http://127.0.0.1:7000"},
		{"0.0.0.0:8766", "https://aha.example.test/", "https://aha.example.test"},
	}
	for _, test := range tests {
		if actual := resolveAgentAPIURL(test.listen, test.configured); actual != test.expected {
			t.Errorf("resolveAgentAPIURL(%q, %q) = %q, want %q", test.listen, test.configured, actual, test.expected)
		}
	}
}

func TestValidateAgentAPIURLRequiresHTTPSOffLoopback(t *testing.T) {
	for _, value := range []string{"http://127.0.0.1:8766", "http://localhost:8766", "http://[::1]:8766", "https://192.0.2.10"} {
		if err := validateAgentAPIURL(value); err != nil {
			t.Errorf("%s: %v", value, err)
		}
	}
	if err := validateAgentAPIURL("http://192.0.2.10:8766"); err == nil || !strings.Contains(err.Error(), "requires https") {
		t.Fatalf("insecure remote URL error = %v", err)
	}
	if err := validateAgentAPIURL("https://user:secret@example.test"); err == nil {
		t.Fatal("URL credentials were accepted")
	}
}

// TestDeprecatedAgentAPIInsecureSwitchIsNoOp pins that the removed switch is
// still accepted. Existing scheduled tasks pass it; failing to parse would stop
// AHA2 from starting and take every task down with it.
func TestDeprecatedAgentAPIInsecureSwitchIsNoOp(t *testing.T) {
	t.Setenv("AHA2_ALLOW_INSECURE_AGENT_API", "")
	t.Setenv("AHA2_LISTEN", "")
	t.Setenv("AHA2_DATA_DIR", "")
	options, err := parseServeOptions("aha2 serve", []string{
		"--allow-insecure-agent-api", "--agent-api-url", "http://127.0.0.1:8766",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(options.deprecatedAgentAPIInsecure) != 1 || options.deprecatedAgentAPIInsecure[0] != "--allow-insecure-agent-api" {
		t.Fatalf("deprecated settings=%v", options.deprecatedAgentAPIInsecure)
	}
	if options.agentAPIURL != "http://127.0.0.1:8766" {
		t.Fatalf("agent api url=%q", options.agentAPIURL)
	}
}

func TestTopLevelHelpHasNoSideEffects(t *testing.T) {
	t.Setenv("AHA2_DATA_DIR", ".data")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"-h", "--help", "help"} {
		t.Run(arg, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestTopLevelHelpProcess$", "--", arg)
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("help exit: %v\n%s", err, output)
			}
			for _, name := range []string{"Usage: aha2", "serve", "version", "listen", "service run", "db compact", "worktrees inspect|prune", "knowledge-vault", "import-aha1-knowledge", "local-ingest-secret"} {
				if !strings.Contains(string(output), name) {
					t.Errorf("help does not contain %q: %s", name, output)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("help wrote files: %v, %v", entries, err)
			}
		})
	}
}

func TestTopLevelHelpProcess(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" {
		return
	}
	os.Args = []string{"aha2", os.Args[3]}
	main()
}
