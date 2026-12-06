//go:build windows

package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestAgyProfileEnsureWindows(t *testing.T) {
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		t.Skip("powershell.exe is not available")
	}
	parent := filepath.Join(t.TempDir(), agyProfileParent)
	session := filepath.Join(parent, "session-1")
	data := filepath.Join(session, "antigravity-cli")
	command := agyProfileWindowsCommand(agyProfileEnsureWindows)
	command.Env = map[string]string{
		"AHA2_AGY_PROFILE_PARENT": parent,
		"AHA2_AGY_PROFILE_DIR":    session,
		"AHA2_AGY_PROFILE_DATA":   data,
	}
	runner := LocalRunner{}
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := runner.Run(t.Context(), command, nil)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("attempt %d: exit code %d, stderr %q, error %v", attempt, result.ExitCode, result.Stderr, err)
		}
		for _, dir := range []string{parent, session, data} {
			assertPrivateAgyProfileDACL(t, dir)
		}
	}

	t.Run("rejects a directory reparse point", func(t *testing.T) {
		target := t.TempDir()
		link := filepath.Join(parent, "linked-session")
		if err := os.Symlink(target, link); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("symlink creation is unavailable for this Windows user")
		} else if err != nil {
			t.Fatal(err)
		}
		command.Env["AHA2_AGY_PROFILE_DIR"] = link
		command.Env["AHA2_AGY_PROFILE_DATA"] = filepath.Join(link, "antigravity-cli")
		result, err := runner.Run(t.Context(), command, nil)
		if err != nil || result.ExitCode == 0 || !strings.Contains(result.Stderr, "Unexpected reparse point") {
			t.Fatalf("reparse point: exit code %d, stderr %q, error %v", result.ExitCode, result.Stderr, err)
		}
		if _, err := os.Stat(filepath.Join(target, "antigravity-cli")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("reparse point target was used as a profile: stat error %v", err)
		}
	})
}

// Read the DACL through the Windows API independently of the PowerShell script.
func assertPrivateAgyProfileDACL(t *testing.T, dir string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("%s: want protected DACL, got control %#x, error %v", dir, control, err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		t.Fatalf("%s: want a DACL with one ACE, got %+v, error %v", dir, acl, err)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	const inherit = windows.CONTAINER_INHERIT_ACE | windows.OBJECT_INHERIT_ACE
	const fullControl = 0x001f01ff // FILE_ALL_ACCESS
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != inherit || ace.Mask != fullControl {
		t.Fatalf("%s: want an explicit inheritable FullControl allow ACE, got %+v", dir, ace)
	}
	sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
	if !sid.Equals(user.User.Sid) {
		t.Fatalf("%s: got ACE for %s, want the current user %s", dir, sid, user.User.Sid)
	}
}

type agyProfileWindowsTestRunner struct {
	LocalRunner
	home string
}

func (r agyProfileWindowsTestRunner) Run(ctx context.Context, command Command, onLine LineHandler) (Result, error) {
	if command.Executable == "powershell.exe" && len(command.Args) == 5 && strings.Contains(command.Args[4], "[Environment]::GetFolderPath('UserProfile')") {
		return Result{Stdout: r.home}, nil
	}
	return r.LocalRunner.Run(ctx, command, onLine)
}

func TestPrepareAgyProfileWindowsSameSession(t *testing.T) {
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		t.Skip("powershell.exe is not available")
	}
	runner := agyProfileWindowsTestRunner{home: t.TempDir()}
	const sessionID = "session-1"
	first, err := PrepareAgyProfile(t.Context(), runner, sessionID, "first-test-credential")
	if err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	stateFile := filepath.Join(filepath.Dir(first.token), "existing-session-state")
	if err := os.WriteFile(stateFile, []byte("keep this"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := PrepareAgyProfile(t.Context(), runner, sessionID, "second-test-credential")
	if err != nil {
		t.Fatalf("second prepare: %v", err)
	}
	if second.Dir != first.Dir || second.token != first.token {
		t.Fatalf("second prepare resolved a different profile: %q and %q", first.Dir, second.Dir)
	}
	if content, err := os.ReadFile(stateFile); err != nil || string(content) != "keep this" {
		t.Fatalf("existing session state changed: content %q, error %v", content, err)
	}
	if token, err := os.ReadFile(second.token); err != nil || string(token) != "second-test-credential" {
		t.Fatalf("second prepare did not refresh the credential fixture: %v", err)
	}
}
