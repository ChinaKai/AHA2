package agyaccount

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestParseAgyUsage(t *testing.T) {
	const output = `{
	  "status":"SUCCESS",
	  "response":"ignored",
	  "command":{"name":"usage","data":{"groups":[
	    {"name":"fixture-secret","buckets":[
	      {"id":"3p-weekly","window":"weekly","remaining_fraction":0,"reset_time":"2026-12-06T12:00:00Z"},
	      {"id":"3p-5h","window":"5h","disabled":true}
	    ]},
	    {"name":"Gemini Models","buckets":[
	      {"id":"gemini-weekly","window":"weekly","reset_time":"2026-12-06T12:00:00Z"},
	      {"id":"gemini-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},
	      {"id":"unused","remaining_fraction":0.5}
	    ]}
	  ]}}
	}`
	groups, err := parseUsage(output, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	reset := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	empty, full := 0.0, 1.0
	want := []domain.AgyUsageGroup{
		{Name: "Gemini Models", Weekly: &domain.AgyUsageWindow{ResetTime: &reset}, FiveH: &domain.AgyUsageWindow{RemainingFraction: &full}},
		{Name: "Claude and GPT models", Weekly: &domain.AgyUsageWindow{RemainingFraction: &empty, ResetTime: &reset}, FiveH: &domain.AgyUsageWindow{Disabled: true}},
	}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("parsed quota = %#v, want %#v", groups, want)
	}

	const partial = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","disabled":true}]}]}}}`
	groups, err = parseUsage(partial, "owner@example.test")
	if err != nil || len(groups) != 1 || groups[0].Weekly == nil || !groups[0].Weekly.Disabled || groups[0].FiveH != nil {
		t.Fatalf("parsed partial quota = %#v, %v", groups, err)
	}
}

func TestParseAgyUsage164(t *testing.T) {
	const output = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
   {"buckets":[
     {"id":"gemini-weekly","remaining_fraction":1.0013383626937866},
     {"id":"gemini-5h","remaining_fraction":0.75}
   ]},
   {"buckets":[
     {"id":"3p-weekly","remaining_fraction":0.5},
     {"id":"3p-5h","disabled":true,"remaining_fraction":1}
   ]}
 ]}}}`
	groups, err := parseUsage(output, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.AgyUsageGroup{
		{Name: "Gemini Models", Weekly: &domain.AgyUsageWindow{RemainingFraction: new(1.0)}, FiveH: &domain.AgyUsageWindow{RemainingFraction: new(0.75)}},
		{Name: "Claude and GPT models", Weekly: &domain.AgyUsageWindow{RemainingFraction: new(0.5)}, FiveH: &domain.AgyUsageWindow{Disabled: true, RemainingFraction: new(1.0)}},
	}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("parsed quota = %#v, want %#v", groups, want)
	}
}

func TestParseAgyUsageFractionBounds(t *testing.T) {
	const prefix = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":`
	const suffix = `}]}]}}}`
	for input, want := range map[string]float64{"-0.001": 0, "-0.05": 0, "1.05": 1} {
		groups, err := parseUsage(prefix+input+suffix, "owner@example.test")
		if err != nil {
			t.Errorf("fraction %s: %v", input, err)
			continue
		}
		if got := groups[0].Weekly.RemainingFraction; got == nil || *got != want {
			t.Errorf("fraction %s: want %v", input, want)
		}
	}
	for _, input := range []string{"-1", "-0.1", "-0.050001", "1.050001", "100", "NaN", "Infinity"} {
		if _, err := parseUsage(prefix+input+suffix, "owner@example.test"); !errors.Is(err, ErrUsageOutput) {
			t.Errorf("fraction %s: got %v, want ErrUsageOutput", input, err)
		}
	}
}

func TestParseAgyUsageRejectsAbnormalOutput(t *testing.T) {
	for name, output := range map[string]string{
		"text":          "fixture-secret",
		"error status":  `{"status":"ERROR","error":"fixture-secret"}`,
		"empty window":  `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":null}]}]}}}`,
		"missing quota": `{"status":"SUCCESS","command":{"name":"usage","data":{}}}`,
		"fraction":      `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":1.1}]}]}}}`,
		"reset time":    `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","reset_time":"fixture-secret"}]}]}}}`,
		"extra value":   `{"status":"SUCCESS"} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseUsage(output, "owner@example.test"); !errors.Is(err, ErrUsageOutput) {
				t.Fatal("expected sanitized quota output error")
			}
		})
	}
}

func TestAgyLocalLoginEmail(t *testing.T) {
	const valid = `{"token":{"access_token":"fixture-a","refresh_token":"fixture-r","token_type":"Bearer","expiry":"2099-01-01T10:00:00Z"},"auth_method":"consumer","id_token_email":"Local@Example.Test"}`
	m := New(nil, nil, nil)
	m.SetLocalTokenReader(func() ([]byte, error) { return []byte(valid), nil })
	if got := m.LocalLogin([]domain.AgyAccount{{ID: "agy-local", Email: "LOCAL@example.test"}}); got == nil ||
		*got != (LocalLogin{Email: "local@example.test", AccountID: "agy-local"}) {
		t.Fatalf("matched login = %+v", got)
	}
	if got := m.LocalLogin(nil); got == nil ||
		*got != (LocalLogin{Email: "local@example.test", ImportHint: "import_local_login"}) {
		t.Fatalf("unimported login = %+v", got)
	}
	for _, data := range []string{
		`{"token":{"access_token":"fixture-a","refresh_token":"fixture-r","token_type":"Bearer","expiry":"2099-01-01T10:00:00Z"},"auth_method":"consumer"}`,
		`{"token":{"access_token":"fixture-a","refresh_token":"fixture-r","token_type":"Bearer","expiry":"2099-01-01T10:00:00Z"},"auth_method":"consumer","id_token_email":"not an email"}`,
		`{"token":`,
	} {
		m.SetLocalTokenReader(func() ([]byte, error) { return []byte(data), nil })
		if email, err := m.localEmail(); email != "" || !errors.Is(err, ErrInvalidToken) || m.LocalLogin(nil) != nil {
			t.Fatal("invalid credential produced a local login")
		}
	}
	m.SetLocalTokenReader(func() ([]byte, error) { return nil, ErrLocalUnavailable })
	if m.LocalLogin(nil) != nil {
		t.Fatal("missing credential produced a local login")
	}
}

func TestUsageRejectsConflictingIdentity(t *testing.T) {
	const data = `{"status":"SUCCESS","email":"OWNER@example.test","command":{"name":"usage","data":{"account":{"email":"other@example.test"},"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":1}]}]}}}`
	if groups, err := parseUsage(data, "owner@example.test"); !errors.Is(err, ErrProfileIdentityMismatch) || len(groups) != 0 {
		t.Fatal("accepted a conflicting account from the CLI")
	}
}
