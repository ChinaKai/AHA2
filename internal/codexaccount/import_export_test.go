package codexaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// configureImportValidation points the manager at a local fake that accepts the
// unexpired test access tokens without ever touching the real OpenAI service.
func configureImportValidation(t *testing.T, manager *Manager) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			_ = json.NewEncoder(writer).Encode(map[string]any{})
		case "/models":
			_ = json.NewEncoder(writer).Encode(map[string]any{"models": []any{}})
		case "/oauth/token":
			_ = json.NewEncoder(writer).Encode(map[string]string{
				"access_token": "validation-access", "refresh_token": "validation-refresh",
			})
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	manager.SetHTTPEndpoints(server.URL+"/oauth/token", server.URL+"/usage", server.URL+"/models")
}

func fakeExportRow(t *testing.T, number int) map[string]string {
	t.Helper()
	return map[string]string{
		"type": "codex", "account_structure": "personal",
		"account_id":    fmt.Sprintf("00000000-0000-4000-8000-%012d", number),
		"email":         fmt.Sprintf("codex-%d@example.test", number),
		"id_token":      unsignedJWT(t, map[string]any{"sub": "fake-user"}),
		"access_token":  unsignedJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix()}),
		"refresh_token": fmt.Sprintf("test-only-refresh-%d", number),
		"expired":       "2020-01-01T00:00:00.000Z",
		"last_refresh":  "2019-12-31T23:00:00.000Z",
	}
}

func TestImportCodexExportAddsThenUpdatesFive(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := New(ctx, store, secrets, "", "test-codex-binary-unavailable")
	configureImportValidation(t, manager)
	var rows []map[string]string
	for i := 1; i <= 5; i++ {
		rows = append(rows, fakeExportRow(t, i))
	}
	first, err := manager.ImportExport(ctx, mustJSON(rows), "Work")
	if err != nil || first.Imported != 5 || first.Updated != 0 || first.Failed != 0 {
		t.Fatalf("first import = %+v, %v", first, err)
	}
	for i, entry := range first.Results {
		account := store.items[entry.ID]
		metadata, err := parseAuth([]byte(secrets.items[account.CredentialRef]))
		if err != nil {
			t.Fatal(err)
		}
		tokens, _ := metadata.Raw["tokens"].(map[string]any)
		if entry.Index != i+1 || entry.Status != "imported" || entry.Warning != "" ||
			entry.Email != rows[i]["email"] || account.Label != "Work" || account.AccountID != rows[i]["account_id"] ||
			metadata.Raw["auth_mode"] != "chatgpt" || metadata.Raw["OPENAI_API_KEY"] != nil ||
			metadata.Raw["last_refresh"] != rows[i]["last_refresh"] || tokens["refresh_token"] != rows[i]["refresh_token"] {
			t.Fatalf("account %d was not normalized", i+1)
		}
	}
	before := make(map[string]string, len(secrets.items))
	for key, value := range secrets.items {
		before[key] = value
	}
	second, err := manager.ImportExport(ctx, mustJSON(rows), "")
	if err != nil || second.Imported != 0 || second.Updated != 0 || second.Failed != 5 || len(store.items) != 5 {
		t.Fatalf("second import = %+v, %v", second, err)
	}
	for i, entry := range second.Results {
		if entry.Status != "failed" || entry.Reason != "already_present" || entry.ID != first.Results[i].ID {
			t.Fatalf("account %d was not reported as already present: %+v", i+1, entry)
		}
	}
	for key, value := range before {
		if secrets.items[key] != value {
			t.Fatalf("already-present import changed credential %s", key)
		}
	}
}

func TestImportCodexExportReportsSafePartialResults(t *testing.T) {
	ctx := context.Background()
	manager := New(ctx, &fakeAccountStore{items: map[string]domain.CodexAccount{}},
		&fakeSecretStore{items: map[string]string{}}, "", "test-codex-binary-unavailable")
	configureImportValidation(t, manager)
	var rows []any
	var reasons []string
	for i, field := range []string{"id_token", "access_token", "refresh_token", "account_id", "type"} {
		row := fakeExportRow(t, i+1)
		delete(row, field)
		rows = append(rows, row)
		reason := "missing_" + field
		if field == "type" {
			reason = "invalid_type"
		}
		reasons = append(reasons, reason)
	}
	valid := fakeExportRow(t, 8)
	delete(valid, "email")
	valid["expired"] = "invalid timestamp"
	rows = append(rows, "test-only-refresh-marker", valid)
	reasons = append(reasons, "invalid_entry", "")
	result, err := manager.ImportExport(ctx, mustJSON(rows), "")
	if err != nil || result.Imported != 1 || result.Failed != 6 {
		t.Fatalf("partial import = %+v, %v", result, err)
	}
	for i, entry := range result.Results {
		if entry.Index != i+1 || entry.Reason != reasons[i] {
			t.Errorf("row %d: unexpected result %+v", i+1, entry)
		}
	}
	if result.Results[6].Warning != "invalid_expired" {
		t.Fatal("invalid expired value did not produce a warning")
	}
	response, err := json.Marshal(result)
	if err != nil || strings.Contains(string(response), valid["refresh_token"]) {
		t.Fatal("result encoding leaked a credential")
	}
	for _, payload := range []string{`{}`, `[]`, `null`, `["test-only-refresh-marker"`, `[{}] {}`} {
		if _, err := manager.ImportExport(ctx, []byte(payload), ""); err == nil || err.Error() != "invalid_codex_export" {
			t.Fatalf("invalid export returned %v", err)
		}
	}
	excess := "[" + strings.Repeat("null,", MaxImportAccounts) + "null]"
	if _, err := manager.ImportExport(ctx, []byte(excess), ""); err == nil || err.Error() != "too_many_codex_accounts" {
		t.Fatalf("oversized export returned %v", err)
	}
}

type rejectImportUpdates struct{ *fakeAccountStore }

func (r rejectImportUpdates) UpsertCodexAccount(context.Context, domain.CodexAccount) error {
	return errors.New("test-only-storage-error-with-secret")
}

func TestImportCodexExportPrefersAccountIDAndRetainsCredentialsOnSaveFailure(t *testing.T) {
	ctx := context.Background()
	row := fakeExportRow(t, 1)
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{
		"matched-id":    {ID: "matched-id", AccountID: row["account_id"], Email: "old@example.test"},
		"matched-email": {ID: "matched-email", Email: row["email"]},
	}}
	key := credentialRef("matched-id")
	secrets := &fakeSecretStore{items: map[string]string{key: "test-old-credential"}}
	manager := New(ctx, rejectImportUpdates{store}, secrets, "", "test-codex-binary-unavailable")
	configureImportValidation(t, manager)
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Reason != "save_failed" {
		t.Fatalf("failed update returned %+v, %v", result, err)
	}
	if len(secrets.items) != 1 || secrets.items[key] != "test-old-credential" {
		t.Fatal("failed update lost the existing credential")
	}
	manager.store = store
	result, err = manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Updated != 1 || result.Results[0].ID != "matched-id" {
		t.Fatalf("exact account ID did not win: %+v, %v", result, err)
	}
}

func TestImportCodexExportKeepsDistinctIDsWithSameEmail(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := New(ctx, store, secrets, "", "test-codex-binary-unavailable")
	configureImportValidation(t, manager)
	first, second := fakeExportRow(t, 1), fakeExportRow(t, 2)
	second["email"] = first["email"]
	first["refresh_token"], second["refresh_token"] = "test-refresh-one", "test-refresh-two"
	rows := []map[string]string{first, second}
	result, err := manager.ImportExport(ctx, mustJSON(rows), "")
	if err != nil || result.Imported != 2 || len(store.items) != 2 {
		t.Fatalf("same email import did not retain both accounts: %+v, %v", result, err)
	}
	for i, entry := range result.Results {
		account := store.items[entry.ID]
		stored, err := parseAccountCredentials([]byte(secrets.items[account.CredentialRef]))
		if err != nil || account.AccountID != rows[i]["account_id"] || stored.RefreshToken != rows[i]["refresh_token"] {
			t.Fatalf("account %d did not retain its own credentials", i+1)
		}
	}
	// The legacy record with an empty account ID can still be reused by email.
	legacy := fakeExportRow(t, 3)
	store.items["legacy-email-id"] = domain.CodexAccount{ID: "legacy-email-id", Email: legacy["email"]}
	result, err = manager.ImportExport(ctx, mustJSON([]any{legacy}), "")
	if err != nil || result.Updated != 1 || result.Results[0].ID != "legacy-email-id" ||
		store.items["legacy-email-id"].AccountID != legacy["account_id"] {
		t.Fatalf("email fallback did not update the legacy record: %+v, %v", result, err)
	}
}
