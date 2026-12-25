package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ChinaKai/AHA2/internal/instancelock"
	"github.com/ChinaKai/AHA2/internal/selfupdate"
)

// Exercise runControlPlane -> httpapi.New, including the error from New
// while the updater's own lock (not the data directory lock) is held.
func TestSelfUpdateStartupRecoversWithoutRestart(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, home)
	}
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "self-update")
	lock, err := instancelock.Acquire(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	path := filepath.Join(root, "status.json")
	const seed = `{"state":"verifying","job_id":"0123456789abcdef01234567","target_version":"v0.5.717"}`
	if err := os.WriteFile(path, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	base, stop := startVaultTestControlPlane(t, dataDir, copyVaultTestClaude(t))
	defer stop()
	request := newVaultStartupTestClient(t, &base)
	request(http.MethodGet, "system/update", nil, http.StatusInternalServerError, nil)
	if data, err := os.ReadFile(path); err != nil || string(data) != seed {
		t.Fatalf("changed during contention: %q, %v", data, err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	var view selfupdate.View
	request(http.MethodGet, "system/update", nil, http.StatusOK, &view)
	if view.Status.State != selfupdate.Failed || view.Status.TargetVersion != "v0.5.717" || view.Status.Error == "" {
		t.Fatalf("recovered status = %+v", view.Status)
	}
}
