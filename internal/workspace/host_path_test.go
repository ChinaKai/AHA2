package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fakeWindowsSources(env map[string]string, registry func() registryEnvironment, dirs ...string) hostPathSources {
	existing := map[string]bool{}
	for _, dir := range dirs {
		existing[strings.ToLower(dir)] = true
	}
	return hostPathSources{
		goos:     "windows",
		getenv:   func(name string) string { value, _ := lookupFold(env, name); return value },
		home:     func() (string, error) { return env["USERPROFILE"], nil },
		registry: registry,
		isDir:    func(path string) bool { return existing[strings.ToLower(path)] },
		glob:     func(string) ([]string, error) { return nil, nil },
	}
}

func TestSearchPathWindowsMergesLiveRegistryPath(t *testing.T) {
	env := map[string]string{
		"USERPROFILE": `C:\Users\u`, "APPDATA": `C:\Users\u\AppData\Roaming`,
		"LOCALAPPDATA": `C:\Users\u\AppData\Local`, "ProgramFiles": `C:\Program Files`,
	}
	registry := func() registryEnvironment {
		return registryEnvironment{
			Machine: map[string]string{"Path": `C:\WINDOWS\system32;%ProgramFiles%\nodejs\;%SystemRoot%`, "SystemRoot": `C:\WINDOWS`},
			User: map[string]string{
				"PATH":     `%USERPROFILE%\AppData\Roaming\npm;%NVM_HOME%;%NOT_SET%\bin;;C:\Tools`,
				"NVM_HOME": `%APPDATA%\nvm`,
			},
		}
	}
	sources := fakeWindowsSources(env, registry, `C:\Users\u\AppData\Local\Volta\bin`, `C:\Program Files\nodejs`)
	got := strings.Split(sources.searchPath(`C:\Windows\System32;C:\Tools\`), ";")
	want := []string{
		`C:\Users\u\.local\bin`, `C:\Users\u\AppData\Roaming\npm`, `C:\Users\u\AppData\Local\Volta\bin`,
		`C:\Windows\System32`, `C:\Tools\`,
		`C:\Program Files\nodejs\`, `C:\WINDOWS`, `C:\Users\u\AppData\Roaming\nvm`,
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("unexpected search path:\n got %q\nwant %q", got, want)
	}
}

// An installer that edits the user PATH while AHA runs must be visible on the
// very next lookup; nothing may be cached from the earlier call.
func TestSearchPathWindowsReadsRegistryOnEveryCall(t *testing.T) {
	userPath := ""
	registry := func() registryEnvironment {
		return registryEnvironment{User: map[string]string{"Path": userPath}}
	}
	sources := fakeWindowsSources(map[string]string{"USERPROFILE": `C:\Users\u`}, registry)
	if strings.Contains(sources.searchPath(`C:\Windows`), `claude`) {
		t.Fatal("claude directory present before installation")
	}
	userPath = `C:\Users\u\AppData\Local\Programs\claude`
	if !strings.Contains(sources.searchPath(`C:\Windows`), `C:\Users\u\AppData\Local\Programs\claude`) {
		t.Fatal("registry PATH written after the first lookup was not merged")
	}
}

func TestSearchPathWindowsToleratesUnreadableRegistry(t *testing.T) {
	registry := func() registryEnvironment { return registryEnvironment{} }
	sources := fakeWindowsSources(map[string]string{}, registry)
	if got := sources.searchPath(`C:\Windows;C:\Tools`); got != `C:\Windows;C:\Tools` {
		t.Fatalf("inherited PATH should survive an empty registry, got %q", got)
	}
	sources.registry = nil
	if got := sources.searchPath(`C:\Windows`); got != `C:\Windows` {
		t.Fatalf("missing registry reader should be ignored, got %q", got)
	}
}

func TestExpandWindowsEnvironmentRejectsUnsafeReferences(t *testing.T) {
	lookup := func(name string) (string, bool) {
		switch name {
		case "LOOP":
			return "%LOOP%", true
		case "HOME":
			return `C:\Users\u`, true
		}
		return "", false
	}
	if got, ok := expandWindowsEnvironment(`%HOME%\bin`, lookup, 0); !ok || got != `C:\Users\u\bin` {
		t.Fatalf("simple expansion failed: %q %v", got, ok)
	}
	for _, input := range []string{`%LOOP%\bin`, `%MISSING%\bin`, `%%\bin`} {
		if got, ok := expandWindowsEnvironment(input, lookup, 0); ok {
			t.Fatalf("%q should be rejected, got %q", input, got)
		}
	}
	if got, ok := expandWindowsEnvironment(`C:\100%\bin`, lookup, 0); !ok || got != `C:\100%\bin` {
		t.Fatalf("a lone percent sign is literal: %q %v", got, ok)
	}
}

func TestSearchPathPOSIXAddsExistingPackageManagerDirectories(t *testing.T) {
	home := t.TempDir()
	for _, dir := range []string{".volta/bin", ".npm-global/bin", ".local/share/fnm/aliases/default/bin"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	system := map[string]bool{"/usr/local/bin": true, "/opt/homebrew/bin": true}
	sources := hostPathSources{
		goos: "linux", getenv: func(string) string { return "" }, home: func() (string, error) { return home, nil },
		isDir: func(path string) bool {
			if system[path] {
				return true
			}
			info, err := os.Stat(path)
			return err == nil && info.IsDir() && strings.HasPrefix(path, home)
		},
		glob: filepath.Glob,
	}
	got := strings.Split(sources.searchPath("/usr/bin:/bin:/usr/local/bin/"), ":")
	want := []string{
		filepath.Join(home, ".local/bin"), filepath.Join(home, "bin"),
		filepath.Join(home, ".npm-global/bin"), filepath.Join(home, ".volta/bin"),
		filepath.Join(home, ".local/share/fnm/aliases/default/bin"),
		"/usr/bin", "/bin", "/usr/local/bin/", "/opt/homebrew/bin",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("unexpected search path:\n got %q\nwant %q", got, want)
	}
	for _, missing := range []string{".bun/bin", ".yarn/bin", "/snap/bin"} {
		if strings.Contains(strings.Join(got, ":"), missing) {
			t.Fatalf("absent directory %s was added", missing)
		}
	}
}

// The core regression: a CLI installed after AHA started (here into a
// directory that did not exist at the first lookup) is found by the next
// lookup and runs through LocalRunner without restarting anything.
func TestLookPathLiveFindsCLIInstalledAfterFirstMiss(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture is POSIX only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	const name = "aha-late-installed-cli"
	if _, err := LookPathLive(name); !errors.Is(err, ErrExecutableNotFound) {
		t.Fatalf("expected a miss before installation, got %v", err)
	}
	binDir := filepath.Join(home, ".volta", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(binDir, name)
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho late 1.2.3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := LookPathLive(name)
	if err != nil || resolved != script {
		t.Fatalf("expected %s after installation, got %q %v", script, resolved, err)
	}
	result, err := LocalRunner{}.Run(context.Background(), Command{Executable: name, Args: []string{"--version"}, Timeout: 15 * time.Second}, nil)
	if err != nil || result.ExitCode != 0 || !strings.Contains(result.Stdout, "late 1.2.3") {
		t.Fatalf("LocalRunner did not run the late CLI: %#v %v", result, err)
	}
	if err := os.Chmod(script, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LookPathLive(name); err == nil {
		t.Fatal("a non-executable file must not resolve")
	}
	if got, err := LookPathLive(script); err == nil || got != "" {
		t.Fatalf("explicit non-executable path must not resolve: %q %v", got, err)
	}
}

func TestAgyBootstrapEnvironmentUsesLiveSearchPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX home layout")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin")
	nodeDir := filepath.Join(home, ".volta", "bin")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := environmentValue(agyBootstrapEnvironment(t.TempDir()), "PATH")
	if !strings.Contains(path, nodeDir) || !strings.Contains(path, "/usr/bin") {
		t.Fatalf("agy bootstrap PATH should include live directories, got %q", path)
	}
}

// A PATH set in the command environment is searched before the process PATH,
// so a caller can pin which copy of a CLI runs.
func TestLocalRunnerExplicitPathBeatsProcessPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture is POSIX only")
	}
	const name = "aha-explicit-path-cli"
	write := func(output string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho "+output+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	processDir, explicitDir := write("process"), write("explicit")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", processDir+string(os.PathListSeparator)+"/usr/bin:/bin")
	run := func(env map[string]string) string {
		t.Helper()
		result, err := LocalRunner{}.Run(context.Background(), Command{Executable: name, Env: env, Timeout: 15 * time.Second}, nil)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("run: %#v %v", result, err)
		}
		return strings.TrimSpace(result.Stdout)
	}
	if got := run(nil); got != "process" {
		t.Fatalf("without an explicit PATH the process PATH wins, got %q", got)
	}
	if got := run(map[string]string{"PATH": explicitDir + ":/usr/bin:/bin"}); got != "explicit" {
		t.Fatalf("the explicit PATH must win, got %q", got)
	}
	// Not on the explicit PATH: no fallback to the process PATH, which has it.
	result, err := LocalRunner{}.Run(context.Background(), Command{Executable: name, Env: map[string]string{"PATH": t.TempDir() + ":/usr/bin:/bin"}, Timeout: 15 * time.Second}, nil)
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("a miss on the explicit PATH must fail, got %#v %v", result, err)
	}
	if strings.Contains(result.Stdout, "process") {
		t.Fatalf("ran the process PATH copy: %q", result.Stdout)
	}
}
