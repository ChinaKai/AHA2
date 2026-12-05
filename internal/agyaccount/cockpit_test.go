package agyaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestCockpitLimitsAndSingleFormat(t *testing.T) {
	var rows []string
	for i := 1; i <= 26; i++ {
		rows = append(rows, fmt.Sprintf(`{"email":"account%d@example.test","refresh_token":"fixture"}`, i))
		data := []byte("[" + strings.Join(rows, ",") + "]")
		entries, err := parseCockpit(data)
		if i <= 25 && (err != nil || len(entries) != i || entries[i-1].detail != "") {
			t.Fatalf("%d accounts: rejected valid array", i)
		}
		if i > 25 && !errors.Is(err, ErrInvalidCockpit) {
			t.Fatalf("%d accounts: accepted oversized array", i)
		}
	}
	valid := "[" + rows[0] + "]"
	full := valid + strings.Repeat(" ", MaxCockpitBytes-len(valid))
	if _, err := parseCockpit([]byte(full)); err != nil {
		t.Fatal("rejected file at byte limit")
	}
	for _, invalid := range []string{`null`, `[]`, `[{]`, syntheticToken, full + " ", valid + ` {}`} {
		if _, err := parseCockpit([]byte(invalid)); !errors.Is(err, ErrInvalidCockpit) {
			t.Fatal("accepted invalid file")
		}
	}
}

func TestCockpitRowValidation(t *testing.T) {
	for _, tc := range []struct{ row, detail string }{
		{`null`, "expected_object"},
		{`{"refresh_token":"fixture"}`, "invalid_email"},
		{`{"email":"","refresh_token":"fixture"}`, "invalid_email"},
		{`{"email":"not-an-email","refresh_token":"fixture"}`, "invalid_email"},
		{`{"email":"Name <x@example.test>","refresh_token":"fixture"}`, "invalid_email"},
		{`{"email":"x@example.test"}`, "invalid_refresh_token"},
		{`{"email":"x@example.test","refresh_token":null}`, "invalid_refresh_token"},
		{`{"email":"x@example.test","refresh_token":""}`, "invalid_refresh_token"},
		{`{"email":"x@example.test","refresh_token":"with space"}`, "invalid_refresh_token"},
		{`{"email":"x@example.test","refresh_token":"with\u0085control"}`, "invalid_refresh_token"},
		{`{"email":"x@example.test","refresh_token":"with\u0000control"}`, "invalid_refresh_token"},
		{`{"email":"x@example.test","refresh_token":"` + strings.Repeat("x", maxRefreshTokenBytes+1) + `"}`, "invalid_refresh_token"},
		{`{"email":"x@example.test","refresh_token":"a","refresh_token":"b"}`, "duplicate_field"},
		{`{"email":"x@example.test","refresh_token":"fixture","label":"extra"}`, "unknown_field"},
		{`{"email":"x@example.test","refresh_token":"fixture","project_id":"p","tags":["t"],"notes":"n"}`, ""},
	} {
		entries, err := parseCockpit([]byte("[" + tc.row + "]"))
		if err != nil || len(entries) != 1 || entries[0].detail != tc.detail {
			t.Fatalf("expected row result %q", tc.detail)
		}
	}
}

func TestCockpitImportVerifiesIdentityPreservesFailuresAndRotation(t *testing.T) {
	manager, _ := testManager(t)
	first := seedAccount(t, manager)
	refreshCalls := 0
	manager.bootstrap = func(_ context.Context, seed string) (string, error) {
		refreshCalls++
		var envelope struct {
			Token struct {
				Access  string `json:"access_token"`
				Refresh string `json:"refresh_token"`
			} `json:"token"`
			Method string `json:"auth_method"`
			Email  string `json:"id_token_email"`
		}
		if json.Unmarshal([]byte(seed), &envelope) != nil || envelope.Token.Access != "" ||
			envelope.Email != "" || envelope.Method != "consumer" ||
			strings.Contains(seed, "private metadata") {
			t.Fatal("bootstrap seeded an unverified identity or copied import metadata")
		}
		credential := strings.ReplaceAll(syntheticToken, "2026-12-04T10:00:00Z", "2099-01-01T00:00:00Z")
		credential = strings.ReplaceAll(credential, "synthetic-refresh", "rotated-"+envelope.Token.Refresh)
		switch envelope.Token.Refresh {
		case "fixture-invalid-grant":
			return "", errors.New("invalid_grant: private provider response")
		case "fixture-identity-mismatch":
			return strings.ReplaceAll(credential, "owner@example.test", "other@example.test"), nil
		case "fixture-missing-id-token":
			return strings.ReplaceAll(credential, "owner@example.test", ""), nil
		case "fixture-new":
			return strings.ReplaceAll(credential, "owner@example.test", "new@example.test"), nil
		default:
			return credential, nil
		}
	}
	for _, tc := range []struct{ refresh, reason string }{
		{"fixture-invalid-grant", "refresh_failed"},
		{"fixture-identity-mismatch", "identity_mismatch"},
		{"fixture-missing-id-token", "identity_unverified"},
	} {
		input := fmt.Sprintf(`[{"email":"owner@example.test","refresh_token":%q}]`, tc.refresh)
		result, err := manager.Import(t.Context(), []byte(input))
		if err != nil || len(result.Updated) != 0 || len(result.Failed) != 1 || result.Failed[0].Reason != tc.reason {
			t.Fatalf("expected failure %q", tc.reason)
		}
		current, credential, err := manager.accountCredential(t.Context(), first.ID)
		if err != nil || current.CredentialRef != first.CredentialRef || credential != syntheticToken {
			t.Fatal("failed import changed existing credential")
		}
		wire, _ := json.Marshal(result)
		if strings.Contains(string(wire), "fixture-") || strings.Contains(string(wire), "private provider") {
			t.Fatal("failed import exposed credential or provider output")
		}
	}

	result, err := manager.Import(t.Context(), []byte(`[
		{"email":"OWNER@example.test","refresh_token":"fixture-update","notes":"private metadata"},
		{"email":"New@example.test","refresh_token":"fixture-new"},
		{"email":"duplicate@example.test","refresh_token":"fixture"},
		{"email":"DUPLICATE@example.test","refresh_token":"fixture"},
		null
	]`))
	if err != nil || len(result.Created) != 1 || len(result.Updated) != 1 || len(result.Failed) != 3 || refreshCalls != 5 {
		t.Fatal("mixed import returned incorrect counts")
	}
	if result.Updated[0].ID != first.ID || result.Created[0].Email != "new@example.test" ||
		result.Failed[0].Detail != "duplicate_email" || result.Failed[1].Detail != "duplicate_email" ||
		result.Failed[2].Index != 5 {
		t.Fatal("mixed import returned incorrect rows")
	}
	current, credential, err := manager.accountCredential(t.Context(), first.ID)
	if err != nil || !strings.Contains(credential, "rotated-fixture-update") || !current.UpdatedAt.After(first.UpdatedAt) {
		t.Fatal("updated credential lost refresh rotation or account identity")
	}
	if _, ok := manager.secrets.AgyCredential(first.CredentialRef); ok {
		t.Fatal("old credential was retained after successful update")
	}
}

func TestCockpitImportDoesNotRefreshBusyAccount(t *testing.T) {
	manager, _ := testManager(t)
	item := seedAccount(t, manager)
	manager.bootstrap = func(context.Context, string) (string, error) {
		t.Error("busy account reached credential refresh")
		return "", workspace.ErrAgyBootstrapFailed
	}
	unlock, err := manager.LockAccount(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	result, err := manager.Import(t.Context(), []byte(`[{"email":"owner@example.test","refresh_token":"fixture"}]`))
	if err != nil || len(result.Failed) != 1 || result.Failed[0].Reason != "account_busy" {
		t.Fatal("busy account did not return a conflict")
	}
}
