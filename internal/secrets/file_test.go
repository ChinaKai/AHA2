package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestFileStoreRoundTrip(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "secrets.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutMany(map[string]string{"env/test/API_KEY": "secret-value"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	value, ok := reopened.Get("env/test/API_KEY")
	if !ok || value != "secret-value" {
		t.Fatalf("unexpected secret: %q, %v", value, ok)
	}
}

func TestFileStoreEncryptsCodexCredentialsAndReadsLegacyValues(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "secrets.json")
	const ref = "codex-account/legacy/auth"
	const credential = "test-only-legacy-codex-value"
	if err := os.WriteFile(path, []byte(`{"`+ref+`":"`+credential+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := store.Get(ref); !ok || value != credential {
		t.Fatal("legacy Codex credential is unreadable")
	}
	if err := store.PutMany(map[string]string{"codex-account/new/auth": "test-only-new-codex-value"}); err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(disk, []byte(credential)) || bytes.Contains(disk, []byte("test-only-new-codex-value")) ||
		bytes.Count(disk, []byte(codexEncryptedPrefix)) != 2 {
		t.Fatal("Codex values were not encrypted")
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := reopened.Get("codex-account/new/auth"); !ok || value != "test-only-new-codex-value" {
		t.Fatal("encrypted Codex credential is unreadable after restart")
	}
	if err := os.Remove(path + ".key"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("encrypted Codex values opened without their key")
	}
}
