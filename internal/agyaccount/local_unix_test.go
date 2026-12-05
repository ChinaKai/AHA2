//go:build !windows

package agyaccount

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadLocalTokenReadsOnlyARegularServerLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(syntheticToken), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := readLocalToken()
	if err != nil || string(data) != syntheticToken {
		t.Fatalf("local token read = %q, %v", data, err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalToken(); !errors.Is(err, ErrLocalUnavailable) {
		t.Fatalf("missing login = %v", err)
	}

	target := filepath.Join(home, "target-token")
	if err := os.WriteFile(target, []byte(syntheticToken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalToken(); !errors.Is(err, ErrLocalRead) {
		t.Fatalf("symlinked login = %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, MaxTokenBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalToken(); !errors.Is(err, ErrLocalRead) {
		t.Fatalf("oversized login = %v", err)
	}
}

func TestReadTokenFileRejectsDirectoriesAndOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := readTokenFile(dir); !errors.Is(err, ErrLocalRead) {
		t.Fatal("directory was accepted as a token file")
	}
	path := filepath.Join(dir, "token")
	if err := os.WriteFile(path, make([]byte, MaxTokenBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readTokenFile(path); !errors.Is(err, ErrLocalRead) {
		t.Fatal("oversized token file was accepted")
	}
}
