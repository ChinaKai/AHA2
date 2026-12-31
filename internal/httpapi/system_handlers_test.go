package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSystemInfoIncludesVersionAndStartedAt(t *testing.T) {
	started := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	server := New(Config{Version: "0.5.1", WebVersion: "v0.5.1.20260906.abcdef123456", StartedAt: started})
	recorder := httptest.NewRecorder()
	server.systemInfo(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/system", nil))
	var payload struct {
		System struct {
			Version    string    `json:"version"`
			WebVersion string    `json:"web_version"`
			StartedAt  time.Time `json:"started_at"`
		} `json:"system"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || payload.System.Version != "0.5.1" ||
		payload.System.WebVersion != "v0.5.1.20260906.abcdef123456" || !payload.System.StartedAt.Equal(started) {
		t.Fatalf("status=%d system=%#v", recorder.Code, payload.System)
	}
}

func TestSystemInfoFallsBackToCoreVersion(t *testing.T) {
	server := New(Config{Version: "0.5.1"})
	recorder := httptest.NewRecorder()
	server.systemInfo(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/system", nil))
	var payload struct {
		System struct {
			WebVersion string `json:"web_version"`
		} `json:"system"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.System.WebVersion != "0.5.1" {
		t.Fatalf("web version fallback = %q", payload.System.WebVersion)
	}
}

func TestSystemInfoReportsOwnerDataDir(t *testing.T) {
	t.Parallel()
	server, database, _, _ := newDataManagementTestServer(t)
	client := newCookieClient(t)
	url := server.URL + "/api/v1/system"
	response := requestJSON(t, client, http.MethodGet, url, nil, "")
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", response.StatusCode)
	}
	registerOwner(t, client, server.URL)
	for range 2 { // Include the cached snapshot.
		response = requestJSON(t, client, http.MethodGet, url, nil, "")
		var payload struct {
			System struct {
				DataDir string `json:"data_dir"`
			} `json:"system"`
		}
		decodeResponse(t, response, &payload)
		if got := payload.System.DataDir; got == "" || got != database.DataDir() {
			t.Fatalf("system data_dir=%q, want %q", got, database.DataDir())
		}
	}
}
