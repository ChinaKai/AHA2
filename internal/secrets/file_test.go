package secrets

import (
	"bytes"
	"encoding/json"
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
	disk, err := os.ReadFile(path)
	if err != nil || bytes.Contains(disk, []byte(credential)) || !bytes.Contains(disk, []byte(codexEncryptedPrefix)) {
		t.Fatal("opening the secret store did not migrate the legacy credential")
	}
	if err := store.PutMany(map[string]string{"codex-account/new/auth": "test-only-new-codex-value"}); err != nil {
		t.Fatal(err)
	}
	disk, err = os.ReadFile(path)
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
}

func TestFileStoreIsolatesUnreadableCodexCredentials(t *testing.T) {
	for _, fault := range []string{"missing key", "damaged key", "damaged entry"} {
		t.Run(fault, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "secrets.json")
			const affected = "codex-account/affected/auth"
			const healthy = "codex-account/healthy/auth"
			const other = "env/test/API_KEY"
			store, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.PutMany(map[string]string{affected: "fake-affected", healthy: "fake-healthy", other: "fake-other"}); err != nil {
				t.Fatal(err)
			}
			var expected string
			var originalKey []byte
			switch fault {
			case "missing key", "damaged key":
				originalKey, err = os.ReadFile(path + ".key")
				if err != nil {
					t.Fatal(err)
				}
				expected = store.diskValues[affected]
				if fault == "missing key" {
					err = os.Remove(path + ".key")
				} else {
					err = os.WriteFile(path+".key", []byte("invalid-key-fixture"), 0o600)
				}
			case "damaged entry":
				expected = store.diskValues[healthy]
				store.diskValues[affected] = expected
				data, encodeErr := json.Marshal(store.diskValues)
				if encodeErr != nil {
					t.Fatal(encodeErr)
				}
				err = os.WriteFile(path, data, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := reopened.Get(affected); ok {
				t.Fatal("unreadable credential was returned")
			}
			if value, ok := reopened.Get(healthy); (fault == "damaged entry") != ok || (ok && value != "fake-healthy") {
				t.Fatal("unexpected availability of the second Codex credential")
			}
			if value, ok := reopened.Get(other); !ok || value != "fake-other" {
				t.Fatal("unrelated credential was lost")
			}
			if err := reopened.PutMany(map[string]string{other: "fake-new-other"}); err != nil {
				t.Fatal(err)
			}
			if reopened.diskValues[affected] != expected {
				t.Fatal("unrelated write replaced the unreadable ciphertext")
			}
			if fault == "missing key" {
				const newRef = "codex-account/new/auth"
				if err := reopened.PutMany(map[string]string{newRef: "fake-new-account"}); err == nil {
					t.Fatal("a fresh key replaced the missing key while recoverable ciphertext remained")
				}
			}
			if originalKey != nil {
				if err := os.WriteFile(path+".key", originalKey, 0o600); err != nil {
					t.Fatal(err)
				}
				reopened, err = Open(path)
				if err != nil {
					t.Fatal(err)
				}
				if value, ok := reopened.Get(affected); !ok || value != "fake-affected" {
					t.Fatal("restoring the original key did not recover the credential")
				}
			}
		})
	}
}

func TestFileStoreKeepsLegacyCredentialReadableIfMigrationFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.json")
	const legacy = "codex-account/legacy/auth"
	original := []byte(`{"` + legacy + `":"fake-legacy","env/test/API_KEY":"fake-other"}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".key", []byte("invalid-key-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := reopened.Get(legacy); !ok || value != "fake-legacy" {
		t.Fatal("failed migration made the legacy credential unreadable")
	}
	if disk, err := os.ReadFile(path); err != nil || !bytes.Equal(disk, original) {
		t.Fatal("failed migration changed the original file")
	}
}

func TestFeishuWebhookEncryptedAndPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.json")
	vault, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const ref = "feishu-webhook/fixture/example"
	const value = "synthetic-hook-credential"
	if err = vault.PutFeishuWebhook(ref, value); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte(value)) || !bytes.Contains(raw, []byte("feishu-webhook-aes-gcm-v1:")) {
		t.Fatal("expected encrypted credential")
	}
	vault, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := vault.Get(ref); ok || len(vault.Resolve([]string{ref})) != 0 {
		t.Fatal("generic read exposed webhook")
	}
	if vault.PutMany(map[string]string{ref: "replacement"}) == nil {
		t.Fatal("generic overwrite allowed")
	}
	if got, ok := vault.FeishuWebhook(ref); !ok || got != value {
		t.Fatal("credential not restored")
	}
	if err = vault.DeleteMany([]string{ref}); err != nil {
		t.Fatal(err)
	}
	if _, ok := vault.FeishuWebhook(ref); ok {
		t.Fatal("deleted credential readable")
	}
}
