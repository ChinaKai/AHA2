package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type syntheticSelection struct {
	value   string
	changes int
	after   func()
}

func (s *syntheticSelection) Read() (string, error) { return s.value, nil }
func (s *syntheticSelection) Close()                {}
func (s *syntheticSelection) Change(from, to string) error {
	if from != s.value {
		return ErrHostLoginTarget
	}
	s.value = to
	s.changes++
	if s.changes == 1 && s.after != nil {
		s.after()
	}
	return nil
}

func TestHostProfileGuards(t *testing.T) {
	for _, scenario := range []string{"wrong", "unknown-recovery", "cancel", "timeout", "external", "expired", "ambiguous", "stale", "other-session", "changed-org", "changed-current", "denied", "default", "unconfirmed", "second-preview", "busy", "replay"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			selection := &syntheticSelection{}
			p := HostProfiles{Home: t.TempDir(), Provider: "codex", Selection: selection}
			original := p.dir("")
			target := filepath.Join(p.root(), profilePrefix("b")+"1")
			for _, dir := range []string{original, target} {
				if os.MkdirAll(dir, 0700) != nil {
					t.Fatal("fixture")
				}
			}
			a := ProfileIdentity{ID: "a", Organization: "first"}
			b := ProfileIdentity{ID: "b", Organization: "second"}
			if scenario == "default" {
				selection.value = filepath.Join(p.root(), profilePrefix("a")+"1")
				if os.Rename(target, selection.value) != nil {
					t.Fatal("fixture")
				}
				target = original
			}
			if scenario == "ambiguous" && os.Mkdir(target+"dup", 0700) != nil {
				t.Fatal("fixture")
			}
			if scenario == "expired" {
				b.Expired = true
			}
			var recovered bool
			p.Probe = func(c context.Context, dir string, native bool) (ProfileIdentity, error) {
				if c.Err() != nil {
					return ProfileIdentity{}, c.Err()
				}
				if native && selection.changes == 2 {
					if scenario == "unknown-recovery" {
						return ProfileIdentity{}, ErrHostLoginUnknown
					}
					recovered = true
				}
				if dir == target || dir == target+"dup" {
					if native && (scenario == "wrong" || scenario == "unknown-recovery") {
						return a, nil
					}
					return b, nil
				}
				return a, nil
			}
			p.Login = func(context.Context, string) error { t.Fatal("unexpected login"); return nil }
			p.Validate = func(context.Context) error { return nil }
			var gate HostLoginGate
			release, err := gate.BeginHostLogin()
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			r := ProfileRequest{ID: "b", Action: "preview"}
			preview, err := gate.SelectProfile(ctx, p, r)
			if scenario == "ambiguous" {
				if !errors.Is(err, ErrHostLoginUnknown) {
					t.Fatal("ambiguous login accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "expired" {
				if preview.Mode != "enroll" || selection.changes != 0 {
					t.Fatal("expired login selected")
				}
				return
			}
			if preview.Mode != "switch" {
				t.Fatal("wrong mode")
			}
			if scenario == "second-preview" {
				_, _ = gate.SelectProfile(ctx, p, r)
			}
			r.Confirmed, r.Action, r.Confirmation = true, preview.Mode, preview.Confirmation
			want := ErrHostLoginTarget
			switch scenario {
			case "busy":
				if _, ok := gate.TryReadHostLogin(); ok {
					t.Fatal("published provisional login")
				}
				if _, err := gate.BeginHostLogin(); !errors.Is(err, ErrHostLoginBusy) {
					t.Fatal("parallel writer")
				}
				return
			case "wrong":
				want = ErrProfileRestored
			case "unknown-recovery":
				want = ErrProfileRecovery
			case "cancel":
				selection.after = cancel
				want = ErrProfileRestored
			case "timeout":
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 100*time.Millisecond)
				defer stop()
				selection.after = func() { <-ctx.Done() }
				want = ErrProfileRestored
			case "external":
				selection.after = func() { selection.value = "external" }
				want = ErrProfileRecovery
			case "stale":
				gate.preview.until = time.Now().Add(-time.Second)
			case "other-session":
				r.Session = "other"
			case "changed-org":
				b.Organization = "other"
			case "changed-current":
				a.Organization = "other"
			case "unconfirmed":
				r.Confirmed = false
			case "denied":
				p.Validate = func(context.Context) error { return ErrHostLoginTarget }
			case "default", "replay":
				want = nil
			}
			_, err = gate.SelectProfile(ctx, p, r)
			if !errors.Is(err, want) {
				t.Fatalf("unexpected result %v", err)
			}
			if want == ErrProfileRestored && (!recovered || selection.value != "") {
				t.Fatal("original not verified")
			}
			if scenario == "external" && selection.value != "external" {
				t.Fatal("overwrote third party")
			}
			if want == ErrHostLoginTarget && selection.changes != 0 {
				t.Fatal("modified login before consent")
			}
			if want == nil {
				wantPath := target
				if scenario == "default" {
					wantPath = ""
				}
				if selection.value != wantPath {
					t.Fatal("wrong selection")
				}
				if _, err = gate.SelectProfile(ctx, p, r); !errors.Is(err, ErrHostLoginTarget) {
					t.Fatal("confirmation reused")
				}
			}
		})
	}
}
