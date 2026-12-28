package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Run the real owner routes and a fresh JS realm on each reload. Only upstreams
// and CLI binaries are fixtures. The browser doesn't supply account responses.
func TestQuotaBrowser(t *testing.T) {
	if os.Getenv("AHA2_TEST_QUOTA_BROWSER") != "1" {
		t.Skip("requires Web build and Playwright")
	}
	s, dir := hostLoginFixture(t)
	vault, err := secrets.Open(filepath.Join(dir, "fixture-store"))
	if err != nil {
		t.Fatal(err)
	}
	var codex, claude, models atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			models.Add(1)
			fmt.Fprint(w, `{"models":[{"slug":"fixture","visibility":"list"}]}`)
			return
		}
		n := &claude
		if r.URL.Path == "/codex" {
			n = &codex
		}
		switch n.Add(1) {
		case 2:
			w.WriteHeader(503)
			return
		case 3:
			fmt.Fprint(w, `{"rate_limit":{"primary_window":{}}}`)
			return
		case 1:
			if n == &codex {
				fmt.Fprint(w, `{"rate_limit":{"primary_window":{"used_percent":18,"limit_window_seconds":18000}}}`)
			} else {
				fmt.Fprint(w, `{"five_hour":{"utilization":17}}`)
			}
		default:
			if n == &codex {
				fmt.Fprint(w, `{"rate_limit":{"primary_window":{"used_percent":100,"limit_window_seconds":18000}}}`)
			} else {
				fmt.Fprint(w, `{"five_hour":{"utilization":100}}`)
			}
		}
	}))
	defer upstream.Close()
	s.codexAccounts.SetHTTPEndpoints(upstream.URL+"/token", upstream.URL+"/codex", upstream.URL+"/models")
	s.claudeAccounts = claudeaccount.New(t.Context(), s.store, vault, filepath.Join(dir, "fixture-cli"), nil, claudeaccount.WithUsageEndpoint(upstream.URL+"/claude"), claudeaccount.WithFileLocalStore())
	binary := filepath.Join(dir, "fake-agy")
	script := `#!/bin/sh
[ "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1 ] || exit 2
echo x >> "$0.calls"
case $(wc -l < "$0.calls") in
  1) remaining=0.25 ;;
  2) exit 1 ;;
  3) remaining=null ;;
  *) remaining=0 ;;
esac
printf '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":%s}]}]}}}\n' "$remaining"
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	s.agyAccounts = agyaccount.New(s.store, vault, nil)
	s.agyAccounts.SetAgyBinary(binary)
	s.agyAccounts.SetLocalTokenReader(func() ([]byte, error) { return nil, agyaccount.ErrLocalUnavailable })
	a, _, err := s.agyAccounts.ImportNative(t.Context(), []byte(fakeLocalAgyToken), "")
	if err != nil {
		t.Fatal(err)
	}
	web := filepath.Join("..", "..", "web")
	s.web = os.DirFS(filepath.Join(web, "build"))
	server := httptest.NewServer(s.Handler())
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join(web, "tests", "quota.integration.mjs"), server.URL)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Run()
	server.Close()
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(binary + ".calls")
	if string(calls) != "x\nx\nx\nx\n" || codex.Load() != 4 || models.Load() != 4 || claude.Load() != 4 {
		t.Fatal("unexpected upstream count")
	}
	if err = s.store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(dir, "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := db.CodexAccount(t.Context(), "c")
	if err != nil || c.Usage == nil || len(c.Usage.RateLimits) != 1 || c.Usage.RateLimits[0].PrimaryWindow == nil || c.Usage.RateLimits[0].PrimaryWindow.UsedPercent != 100 || c.UsageUpdatedAt.IsZero() {
		t.Fatal("Codex reopen")
	}
	d, err := db.ClaudeAccount(t.Context(), "d")
	if err != nil || d.Usage == nil || d.Usage.FiveHour == nil || d.Usage.FiveHour.RemainingPercent != 0 || d.UsageUpdatedAt == "" {
		t.Fatal("Claude reopen")
	}
	saved, err := db.AgyAccount(t.Context(), a.ID)
	if err != nil || saved.Usage == nil || saved.Usage.CheckedAt.IsZero() || len(saved.Usage.Groups) != 1 || saved.Usage.Groups[0].Weekly == nil || saved.Usage.Groups[0].Weekly.RemainingFraction == nil || *saved.Usage.Groups[0].Weekly.RemainingFraction != 0 {
		t.Fatal("AGY reopen")
	}
}
