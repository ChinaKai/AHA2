package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"testing/fstest"
)

func TestGeneralLanguageSettingPersists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: app.NewService(database, nil, app.StubExecutor{})}).Handler())
	defer server.Close()
	client := newCookieClient(t)
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/settings/general", nil, "")
	var payload struct {
		General domain.GeneralSettings `json:"general"`
	}
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload.General.Language != domain.LanguageAuto {
		t.Fatalf("default general settings = %d %#v", response.StatusCode, payload.General)
	}

	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/settings/general", map[string]any{"language": "en-US"}, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload.General.Language != domain.LanguageEnglish {
		t.Fatalf("update general settings = %d %#v", response.StatusCode, payload.General)
	}

	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/settings/general", map[string]any{"language": "fr-FR"}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid language status = %d", response.StatusCode)
	}
	response.Body.Close()

	stored, err := database.GeneralSettings(ctx)
	if err != nil || stored.Language != domain.LanguageEnglish {
		t.Fatalf("stored language = %#v err=%v", stored, err)
	}
}

// task-1086: the desktop interface scale and font size are saved on the
// server. Each PUT key is optional; an absent key keeps the stored value, and a
// bad value is refused with nothing written.
func TestGeneralSettingsScalesPartialUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "aha2.db")
	database, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: app.NewService(database, nil, app.StubExecutor{})}).Handler())
	defer server.Close()
	client := newCookieClient(t)
	csrf := registerOwner(t, client, server.URL)
	endpoint := server.URL + "/api/v1/settings/general"

	type general struct {
		Language  string `json:"language"`
		UIScale   string `json:"ui_scale"`
		FontScale string `json:"font_scale"`
		UpdatedAt string `json:"updated_at"`
	}
	call := func(method string, body any) (int, general, string) {
		t.Helper()
		response := requestJSON(t, client, method, endpoint, body, csrf)
		var payload struct {
			General general `json:"general"`
			Error   string  `json:"error"`
		}
		decodeResponse(t, response, &payload)
		return response.StatusCode, payload.General, payload.Error
	}
	want := func(label string, got general, language, uiScale, fontScale string) {
		t.Helper()
		if got.Language != language || got.UIScale != uiScale || got.FontScale != fontScale {
			t.Fatalf("%s = %+v, want %s/%s/%s", label, got, language, uiScale, fontScale)
		}
		stored, err := database.GeneralSettings(ctx)
		if err != nil || stored.Language != language || stored.UIScale != uiScale || stored.FontScale != fontScale {
			t.Fatalf("%s stored = %+v err=%v", label, stored, err)
		}
	}

	status, got, _ := call(http.MethodGet, nil)
	if status != http.StatusOK || got.UpdatedAt == "" {
		t.Fatalf("GET = %d %+v", status, got)
	}
	want("defaults", got, domain.LanguageAuto, "auto", "100")

	status, got, _ = call(http.MethodPut, map[string]any{"language": "en-US"})
	if status != http.StatusOK {
		t.Fatalf("language PUT = %d", status)
	}
	want("language only", got, domain.LanguageEnglish, "auto", "100")

	status, got, _ = call(http.MethodPut, map[string]any{"font_scale": "200"})
	if status != http.StatusOK {
		t.Fatalf("font PUT = %d", status)
	}
	want("font only keeps language", got, domain.LanguageEnglish, "auto", "200")

	status, got, _ = call(http.MethodPut, map[string]any{"ui_scale": "150"})
	if status != http.StatusOK {
		t.Fatalf("ui PUT = %d", status)
	}
	want("ui only keeps font and language", got, domain.LanguageEnglish, "150", "200")

	status, got, _ = call(http.MethodPut, map[string]any{"language": "zh-CN"})
	if status != http.StatusOK {
		t.Fatalf("second language PUT = %d", status)
	}
	want("language keeps both scales", got, domain.LanguageSimplified, "150", "200")

	// null is the same as an absent key.
	status, got, _ = call(http.MethodPut, map[string]any{"ui_scale": nil, "font_scale": "175"})
	if status != http.StatusOK {
		t.Fatalf("null ui PUT = %d", status)
	}
	want("null ui_scale", got, domain.LanguageSimplified, "150", "175")

	for _, value := range []any{"", " 150", "90", "250", "AUTO", "1.5"} {
		status, _, code := call(http.MethodPut, map[string]any{"ui_scale": value, "language": "en-US"})
		if status != http.StatusBadRequest || code != "invalid_ui_scale" {
			t.Fatalf("ui_scale %q = %d %q", value, status, code)
		}
		want("after bad ui_scale", general{Language: domain.LanguageSimplified, UIScale: "150", FontScale: "175"}, domain.LanguageSimplified, "150", "175")
	}
	for _, value := range []any{"", "auto", "90", "140", "300", "200%"} {
		status, _, code := call(http.MethodPut, map[string]any{"font_scale": value, "ui_scale": "100"})
		if status != http.StatusBadRequest || code != "invalid_font_scale" {
			t.Fatalf("font_scale %q = %d %q", value, status, code)
		}
		want("after bad font_scale", general{Language: domain.LanguageSimplified, UIScale: "150", FontScale: "175"}, domain.LanguageSimplified, "150", "175")
	}
	status, _, code := call(http.MethodPut, map[string]any{"font_scale": 150})
	if status != http.StatusBadRequest || code != "invalid_json" {
		t.Fatalf("numeric font_scale = %d %q", status, code)
	}
	// Only a JSON object is a patch (task-1087 review S1): a top-level null,
	// array, string or number, or an empty body, is refused without touching
	// the row or the audit.
	before, err := database.GeneralSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"null", " null ", "[]", `"ui_scale"`, "1", "", "{} {}"} {
		request, err := http.NewRequest(http.MethodPut, endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-CSRF-Token", csrf)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Error string `json:"error"`
		}
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusBadRequest || payload.Error != "invalid_json" {
			t.Fatalf("body %q = %d %q", body, response.StatusCode, payload.Error)
		}
	}
	after, err := database.GeneralSettings(ctx)
	if err != nil || !after.UpdatedAt.Equal(before.UpdatedAt) || after != before {
		t.Fatalf("a refused body changed the row: %+v -> %+v err=%v", before, after, err)
	}

	status, got, _ = call(http.MethodPut, map[string]any{"language": "auto", "ui_scale": "auto", "font_scale": "100"})
	if status != http.StatusOK {
		t.Fatalf("reset PUT = %d", status)
	}
	want("all three", got, domain.LanguageAuto, "auto", "100")

	auditDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer auditDB.Close()
	rows, err := auditDB.Query(`SELECT data_json FROM audit_events WHERE action='general_settings.update' ORDER BY sequence`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var audits []map[string]any
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		audits = append(audits, data)
	}
	if len(audits) != 6 {
		t.Fatalf("audit rows = %d (rejected requests must not be audited): %v", len(audits), audits)
	}
	if third := audits[2]; third["language"] != "en-US" || third["ui_scale"] != "150" || third["font_scale"] != "200" {
		t.Fatalf("audit after ui_scale PUT = %v", third)
	}
}

// The saved scales reach the first HTML paint, next to the language.
func TestIndexCarriesSavedScales(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "aha2.db")
	database, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	index := []byte("<!doctype html>\n<html lang=\"zh-CN\">\n<head><script src=\"/assets/assistant/ui-scale.js\"></script></head><body></body></html>")
	server := New(Config{Store: database, Web: fstest.MapFS{"index.html": &fstest.MapFile{Data: index}}})
	get := func(path, acceptLanguage string) string {
		req := httptest.NewRequest(http.MethodGet, "http://example.test"+path, nil)
		req.Header.Set("Accept-Language", acceptLanguage)
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, req)
		return response.Body.String()
	}
	if body := get("/", "zh-CN"); !strings.Contains(body, `<html lang="zh-CN" data-ui-scale-preference="auto" data-font-scale-preference="100">`) {
		t.Fatalf("defaults missing from the first paint: %s", body)
	}
	if _, err := database.UpdateGeneralSettings(ctx, domain.GeneralSettings{Language: domain.LanguageEnglish, UIScale: "125", FontScale: "200"}); err != nil {
		t.Fatal(err)
	}
	// SPA fallback routes get the same document.
	for _, path := range []string{"/", "/index.html", "/tasks/task-1"} {
		body := get(path, "zh-CN")
		if !strings.Contains(body, `<html lang="en-US" data-ui-scale-preference="125" data-font-scale-preference="200">`) {
			t.Fatalf("%s did not carry the saved scales: %s", path, body)
		}
		if strings.Count(body, "<html") != 1 || strings.Count(body, "data-font-scale-preference") != 1 {
			t.Fatalf("%s injected more than once: %s", path, body)
		}
	}
	// A value written outside the API (hand edit, future build) is clamped to
	// the default instead of being echoed into the HTML.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE general_settings SET ui_scale='"><script>', font_scale='999' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if body := get("/", "en-US"); !strings.Contains(body, `<html lang="en-US" data-ui-scale-preference="auto" data-font-scale-preference="100">`) || strings.Contains(body, "<script>") {
		t.Fatalf("unknown stored values reached the first paint: %s", body)
	}
}
