package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type agyRemoveWindowsRunner struct {
	results  []Result
	commands []Command
}

func (r *agyRemoveWindowsRunner) DetectedPlatform() string { return "windows/amd64" }

func (r *agyRemoveWindowsRunner) Run(_ context.Context, command Command, _ LineHandler) (Result, error) {
	index := len(r.commands)
	r.commands = append(r.commands, command)
	if index < len(r.results) {
		return r.results[index], nil
	}
	return Result{}, nil
}

func TestAgyProfileRemoveTokenWindowsCommands(t *testing.T) {
	token := `C:\Users\owner\.aha2-agy-profiles\session-1\antigravity-cli\antigravity-oauth-token`

	t.Run("removes token and temp with explicit missing-only handling", func(t *testing.T) {
		runner := &agyRemoveWindowsRunner{
			results: []Result{{ExitCode: 0}, {ExitCode: 0}},
		}
		profile := AgyProfile{token: token, runner: runner}
		if err := profile.RemoveToken(t.Context()); err != nil {
			t.Fatalf("RemoveToken() = %v, want nil", err)
		}
		if len(runner.commands) != 2 {
			t.Fatalf("ran %d commands, want 2", len(runner.commands))
		}
		wants := []string{
			windowsScript(windowsRemoveFileScript, token),
			windowsScript(windowsRemoveFileScript, token+".tmp"),
		}
		for i, wantScript := range wants {
			cmd := runner.commands[i]
			if cmd.Executable != "powershell.exe" {
				t.Fatalf("command[%d].Executable = %q, want powershell.exe", i, cmd.Executable)
			}
			if len(cmd.Args) < 5 || cmd.Args[3] != "-Command" || cmd.Args[4] != wantScript {
				t.Fatalf("command[%d].Args = %q, want script %q", i, cmd.Args, wantScript)
			}
		}
		if strings.Contains(windowsRemoveFileScript, "SilentlyContinue") {
			t.Fatalf("windowsRemoveFileScript must not use SilentlyContinue: %s", windowsRemoveFileScript)
		}
		for _, required := range []string{
			"[System.IO.FileNotFoundException]",
			"[System.IO.DirectoryNotFoundException]",
			"[IO.File]::Delete($Target)",
			"[Console]::Error.Write($_.Exception.Message)",
			"exit 1",
		} {
			if !strings.Contains(windowsRemoveFileScript, required) {
				t.Fatalf("windowsRemoveFileScript missing %q", required)
			}
		}
	})

	t.Run("propagates failure and still attempts both targets", func(t *testing.T) {
		runner := &agyRemoveWindowsRunner{
			results: []Result{
				{ExitCode: 1, Stderr: "The process cannot access the file because it is being used by another process."},
				{ExitCode: 0},
			},
		}
		profile := AgyProfile{token: token, runner: runner}
		err := profile.RemoveToken(t.Context())
		if !errors.Is(err, ErrAgyProfileRemove) {
			t.Fatalf("RemoveToken() = %v, want ErrAgyProfileRemove", err)
		}
		if len(runner.commands) != 2 {
			t.Fatalf("ran %d commands, want 2", len(runner.commands))
		}
	})
}

func TestAgyProfileRemoveTokenLocal(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(token), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}

	profile := AgyProfile{Dir: dir, token: token, runner: LocalRunner{}}
	// Token exists while .tmp is absent: matches the normal post-Turn state.
	if err := profile.RemoveToken(t.Context()); err != nil {
		t.Fatalf("RemoveToken with missing .tmp = %v, want nil", err)
	}
	if _, err := os.Stat(token); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file still exists: %v", err)
	}

	// Both files absent.
	if err := profile.RemoveToken(t.Context()); err != nil {
		t.Fatalf("RemoveToken when already absent = %v, want nil", err)
	}

	// Parent directory absent.
	missingParent := filepath.Join(dir, "missing-dir", "antigravity-oauth-token")
	missingProfile := AgyProfile{Dir: dir, token: missingParent, runner: LocalRunner{}}
	if err := missingProfile.RemoveToken(t.Context()); err != nil {
		t.Fatalf("RemoveToken with missing parent = %v, want nil", err)
	}
}
