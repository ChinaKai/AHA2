package agyaccount

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Re-exec the test binary as both a console CLI and its ordinary console
// child. No installed agy binary or Windows credential is used.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "usage" || os.Args[1] == "quota-child") {
		os.Exit(fakeWindowsUsage())
	}
	os.Exit(m.Run())
}

func fakeWindowsUsage() int {
	window, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
	visible := windows.NewLazySystemDLL("user32.dll").NewProc("IsWindowVisible")
	for range 10 {
		if shown, _, _ := visible.Call(window); shown != 0 {
			return 1
		}
		time.Sleep(20 * time.Millisecond)
	}
	if os.Args[1] == "quota-child" {
		if marker := os.Getenv("AHA_TEST_QUOTA_CHILD"); marker != "" {
			if os.WriteFile(marker, []byte(strconv.Itoa(os.Getpid())), 0600) != nil {
				return 2
			}
			time.Sleep(30 * time.Second)
		}
		return 0
	}
	if len(os.Args) != 3 || os.Args[2] != "--json" {
		return 2
	}
	email := "host@example.test"
	if os.Getenv("AGY_CLI_FORCE_FILE_TOKEN_STORAGE") == "1" {
		email = "owner@example.test"
		if os.Getenv("HOME") == "" || os.Getenv("USERPROFILE") != os.Getenv("HOME") {
			return 3
		}
		token, err := os.ReadFile(filepath.Join(os.Getenv("USERPROFILE"), ".gemini", "antigravity-cli", "antigravity-oauth-token"))
		if err != nil || string(token) != syntheticToken {
			return 4
		}
	} else if os.Getenv("AHA_TEST_LOCAL") != "yes" {
		return 5
	}
	if exec.Command(os.Args[0], "quota-child").Run() != nil {
		return 6
	}
	fmt.Printf(`{"status":"SUCCESS","command":{"name":"usage","data":{"email":"%s","groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":0.6}]}]}}}`, email)
	return 0
}

func TestWindowsAgyQuotaHiddenTree(t *testing.T) {
	m, _ := testManager(t)
	item := seedAccount(t, m)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m.SetAgyBinary(binary)
	const host = "host@example.test"
	m.SetLocalTokenReader(func() ([]byte, error) {
		return []byte(strings.Replace(syntheticToken, item.Email, host, 1)), nil
	})
	m.SetLocalTokenWriter(func([]byte) error { t.Fatal("unexpected host write"); return nil })
	t.Setenv("AHA_TEST_QUOTA_CHILD", "")
	t.Setenv("AGY_CLI_FORCE_FILE_TOKEN_STORAGE", "")
	t.Setenv("AHA_TEST_LOCAL", "")
	if _, err := m.CheckManagedUsage(t.Context(), item.ID, item.Email); err != nil {
		t.Fatalf("managed CLI or child: %v", err)
	}
	t.Setenv("AHA_TEST_LOCAL", "yes")
	if _, err := m.CheckLocalUsage(t.Context(), host); err != nil {
		t.Fatalf("local CLI or child: %v", err)
	}

	marker := filepath.Join(t.TempDir(), "pid")
	t.Setenv("AHA_TEST_QUOTA_CHILD", marker)
	m.lastUsageStarted = time.Time{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := m.CheckLocalUsage(ctx, host); done <- err }()
	var pid int
	for pid == 0 {
		if ctx.Err() != nil {
			t.Fatal("child never started")
		}
		data, _ := os.ReadFile(marker)
		pid, _ = strconv.Atoi(string(data))
		time.Sleep(10 * time.Millisecond)
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancellation")
	}
	if state, err := windows.WaitForSingleObject(child, 3000); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatal("child survived cancellation")
	}
}
