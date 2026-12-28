package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

const fakeLocalAgyToken = `{"token":{"access_token":"fixture-secret","refresh_token":"fixture-secret","token_type":"Bearer","expiry":"2099-01-01T10:00:00Z"},"auth_method":"consumer","id_token_email":"local@example.test"}`

const fakeAgyUsageOutput = `cat <<'JSON'
{"status":"SUCCESS","response":"fixture-secret","command":{"name":"usage","data":{"groups":[{"name":"fixture-secret","buckets":[{"id":"gemini-weekly","remaining_fraction":0.25,"reset_time":"2099-01-01T09:00:00Z"},{"id":"gemini-5h","disabled":true}]},{"buckets":[{"id":"3p-weekly","remaining_fraction":0.75}]}],"refresh_token":"fixture-secret"}}}
JSON
`

func fakeLocalAgyUsageHandler(t *testing.T, script string) (*Server, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake agy uses a POSIX shell script")
	}
	binary := filepath.Join(t.TempDir(), "fake-agy")
	prefix := `#!/bin/sh
if [ "$#" -ne 2 ] || [ "$1" != usage ] || [ "$2" != --json ]; then
    exit 2
fi
[ -z "$AHA2_AGENT_API_TOKEN" ] && [ -z "$AHA2_AGENT_API_URL" ] || exit 3
`
	if err := os.WriteFile(binary, []byte(prefix+script), 0700); err != nil {
		t.Fatal(err)
	}
	return openLocalAgyUsageHandler(t, binary), binary
}

func openLocalAgyUsageHandler(t *testing.T, binary string) *Server {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(filepath.Dir(binary), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	manager := agyaccount.New(db, nil, nil)
	manager.SetAgyBinary(binary)
	manager.SetLocalTokenReader(func() ([]byte, error) { return []byte(fakeLocalAgyToken), nil })
	return &Server{agyAccounts: manager, store: db}
}

func callLocalAgyUsage(ctx context.Context, server *Server, email string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"email": email})
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/agy-accounts/local-usage", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.checkLocalAgyUsage(response, request)
	return response
}

func assertLocalAgyUsageResponse(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	for _, secret := range []string{"fixture-secret", "access_token", "refresh_token", "credential_ref"} {
		if strings.Contains(response.Body.String(), secret) {
			t.Fatal("quota response contains credential material")
		}
	}
	if response.Code != status {
		t.Fatalf("HTTP status = %d, want %d", response.Code, status)
	}
	if code != "" {
		var body struct {
			Error   string
			Message string
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error != code || body.Message == "" {
			t.Fatalf("expected quota error %q with a readable message", code)
		}
	}
}

func TestAgyLocalUsageHandlerSuccessAndRateLimit(t *testing.T) {
	t.Setenv("AHA2_AGENT_API_TOKEN", "fixture-secret")
	t.Setenv("AHA2_AGENT_API_URL", "http://fixture.example.test")
	server, binary := fakeLocalAgyUsageHandler(t, "printf 'run\\n' >> \"$0.runs\"\n"+fakeAgyUsageOutput)
	stale := callLocalAgyUsage(t.Context(), server, "other@example.test")
	assertLocalAgyUsageResponse(t, stale, http.StatusConflict, "agy_local_login_changed")
	response := callLocalAgyUsage(t.Context(), server, "local@example.test")
	assertLocalAgyUsageResponse(t, response, http.StatusOK, "")
	var payload struct{ Usage domain.AgyUsage }
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	usage := payload.Usage
	if usage.CheckedAt.IsZero() || len(usage.Groups) != 2 ||
		usage.Groups[0].Name != "Gemini Models" ||
		usage.Groups[0].Weekly == nil || usage.Groups[0].Weekly.ResetTime == nil ||
		usage.Groups[0].Weekly.RemainingFraction == nil || *usage.Groups[0].Weekly.RemainingFraction != 0.25 ||
		usage.Groups[0].FiveH == nil || !usage.Groups[0].FiveH.Disabled ||
		usage.Groups[1].Name != "Claude and GPT models" {
		t.Fatal("quota response is missing the expected groups or checked time")
	}
	limited := callLocalAgyUsage(t.Context(), server, "local@example.test")
	assertLocalAgyUsageResponse(t, limited, http.StatusTooManyRequests, "agy_usage_busy")
	if runs, err := os.ReadFile(binary + ".runs"); err != nil || string(runs) != "run\n" {
		t.Fatal("expected exactly one CLI call")
	}
}

func readLocalAgyUsage(t *testing.T, server *Server) *domain.AgyLocalUsage {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/agy-accounts", nil)
	response := httptest.NewRecorder()
	server.listAgyAccounts(response, request)
	assertLocalAgyUsageResponse(t, response, http.StatusOK, "")
	var body struct {
		LocalUsage *domain.AgyLocalUsage `json:"local_usage"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.LocalUsage
}

func TestAgyLocalUsagePersistsAcrossRestartAndFailures(t *testing.T) {
	server, binary := fakeLocalAgyUsageHandler(t, "printf 'run\\n' >> \"$0.runs\"\n"+fakeAgyUsageOutput)
	if got := readLocalAgyUsage(t, server); got != nil {
		t.Fatal("initial GET returned quota without a successful check")
	}
	response := callLocalAgyUsage(t.Context(), server, "LOCAL@example.test")
	assertLocalAgyUsageResponse(t, response, http.StatusOK, "")
	want := &domain.AgyLocalUsage{Email: "local@example.test"}
	var body struct{ Usage domain.AgyUsage }
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want.Usage = body.Usage
	if err := server.store.Close(); err != nil {
		t.Fatal(err)
	}
	server = openLocalAgyUsageHandler(t, binary)
	if got := readLocalAgyUsage(t, server); !reflect.DeepEqual(got, want) {
		t.Fatal("reopened GET did not return the last successful quota result")
	}
	otherToken := strings.Replace(fakeLocalAgyToken, want.Email, "other@example.test", 1)
	server.agyAccounts.SetLocalTokenReader(func() ([]byte, error) { return []byte(otherToken), nil })
	if got := readLocalAgyUsage(t, server); got != nil {
		t.Fatal("GET returned quota for another email")
	}
	server.agyAccounts.SetLocalTokenReader(func() ([]byte, error) { return nil, agyaccount.ErrLocalUnavailable })
	if got := readLocalAgyUsage(t, server); got != nil {
		t.Fatal("GET returned quota without a local login")
	}
	if runs, err := os.ReadFile(binary + ".runs"); err != nil || string(runs) != "run\n" {
		t.Fatal("GET ran the CLI")
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'fixture-secret' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	server.agyAccounts.SetLocalTokenReader(func() ([]byte, error) { return []byte(fakeLocalAgyToken), nil })
	assertLocalAgyUsageResponse(t, callLocalAgyUsage(t.Context(), server, want.Email), http.StatusBadGateway, "agy_usage_failed")
	if got := readLocalAgyUsage(t, server); !reflect.DeepEqual(got, want) {
		t.Fatal("failed check replaced the last successful quota result")
	}
}

func TestAgyLocalUsageHandlerFailures(t *testing.T) {
	for _, tc := range []struct {
		name, script, code string
		status             int
		timeout            time.Duration
	}{
		{"exit failure", "printf 'fixture-secret' >&2\nexit 1\n", "agy_usage_failed", http.StatusBadGateway, 0},
		{"invalid JSON", "printf 'fixture-secret'\n", "agy_usage_invalid_output", http.StatusBadGateway, 0},
		{"timeout", "exec sleep 30\n", "agy_usage_timeout", http.StatusGatewayTimeout, 200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := fakeLocalAgyUsageHandler(t, tc.script)
			ctx := t.Context()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			response := callLocalAgyUsage(ctx, server, "local@example.test")
			assertLocalAgyUsageResponse(t, response, tc.status, tc.code)
		})
	}
}

func TestAgyLocalUsageHandlerRejectsConcurrentCheck(t *testing.T) {
	server, binary := fakeLocalAgyUsageHandler(t, `: > "$0.started"
while [ ! -f "$0.release" ]; do sleep 0.02; done
`+fakeAgyUsageOutput)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- callLocalAgyUsage(ctx, server, "local@example.test") }()
	for {
		if _, err := os.Stat(binary + ".started"); err == nil {
			break
		}
		select {
		case response := <-done:
			t.Fatalf("fake agy ended before it started: HTTP %d", response.Code)
		case <-ctx.Done():
			t.Fatal("fake agy did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	concurrent := callLocalAgyUsage(ctx, server, "local@example.test")
	assertLocalAgyUsageResponse(t, concurrent, http.StatusTooManyRequests, "agy_usage_busy")
	if err := os.WriteFile(binary+".release", nil, 0600); err != nil {
		t.Fatal(err)
	}
	assertLocalAgyUsageResponse(t, <-done, http.StatusOK, "")
}

func TestAgyLocalUsageHandlerDiscardsResultAfterLoginChange(t *testing.T) {
	server, _ := fakeLocalAgyUsageHandler(t, fakeAgyUsageOutput)
	first := true
	server.agyAccounts.SetLocalTokenReader(func() ([]byte, error) {
		if first {
			first = false
			return []byte(fakeLocalAgyToken), nil
		}
		return []byte(strings.Replace(fakeLocalAgyToken, "local@example.test", "other@example.test", 1)), nil
	})
	response := callLocalAgyUsage(t.Context(), server, "local@example.test")
	assertLocalAgyUsageResponse(t, response, http.StatusConflict, "agy_local_login_changed")
}

func TestAgyManagedUsageHandler(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake-agy")
	script := `#!/bin/sh
[ "$#" = 2 ] && [ "$1" = usage ] && [ "$2" = --json ] && [ "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1 ] || exit 2
grep -q managed@example.test "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" || exit 3
` + fakeAgyUsageOutput
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	server := openLocalAgyUsageHandler(t, binary)
	vault, err := secrets.Open(filepath.Join(dir, "synthetic.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := agyaccount.New(server.store, vault, nil)
	server.agyAccounts = m
	m.SetAgyBinary(binary)
	m.SetLocalTokenWriter(func([]byte) error { t.Fatal("unexpected local switch"); return nil })
	account, _, err := m.ImportNative(t.Context(), []byte(strings.ReplaceAll(fakeLocalAgyToken, "local@", "managed@")), "")
	if err != nil {
		t.Fatal(err)
	}
	call := func(email string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"email": email})
		request := httptest.NewRequest(http.MethodPost, "/api/v1/agy-accounts/"+account.ID+"/usage", strings.NewReader(string(body)))
		request.SetPathValue("id", account.ID)
		response := httptest.NewRecorder()
		server.checkManagedAgyUsage(response, request)
		return response
	}
	for _, hasLocal := range []bool{false, true} {
		m.SetLocalTokenReader(func() ([]byte, error) {
			if !hasLocal {
				return nil, agyaccount.ErrLocalUnavailable
			}
			return []byte(fakeLocalAgyToken), nil
		})
		response := call(account.Email)
		assertLocalAgyUsageResponse(t, response, http.StatusOK, "")
		var got struct {
			ID    string `json:"account_id"`
			Usage domain.AgyUsage
		}
		if json.Unmarshal(response.Body.Bytes(), &got) != nil || got.ID != account.ID || len(got.Usage.Groups) != 2 {
			t.Fatal("missing scoped usage")
		}
		list := httptest.NewRecorder()
		server.listAgyAccounts(list, httptest.NewRequest(http.MethodGet, "/api/v1/agy-accounts", nil))
		assertLocalAgyUsageResponse(t, list, http.StatusOK, "")
		var result struct {
			Accounts []struct {
				ID string
				Usage *domain.AgyUsage
			}
		}
		if json.Unmarshal(list.Body.Bytes(), &result) != nil || len(result.Accounts) != 1 ||
			result.Accounts[0].ID != account.ID || !reflect.DeepEqual(result.Accounts[0].Usage, &got.Usage) {
			t.Fatal("GET lost the managed quota or its original check time after a successful POST")
		}
		if readLocalAgyUsage(t, server) != nil {
			t.Fatal("local quota overwritten")
		}
	}
	assertLocalAgyUsageResponse(t, call("local@example.test"), http.StatusConflict, "agy_usage_identity")
}
