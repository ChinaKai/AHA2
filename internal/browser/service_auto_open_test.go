package browser_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/browser/browsertest"
	"github.com/ChinaKai/AHA2/internal/domain"
)

type nonWindowHost struct {
	browser.Host
}

func TestServiceAutoOpenLifecycleAndFallback(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	task := f.task
	draftTask := task
	draftTask.ID = domain.NewID("task")
	draftTask.Code = "DRAFT-1"
	draftTask.Status = domain.TaskDraft
	if err := f.store.CreateTask(ctx, draftTask); err != nil {
		t.Fatal(err)
	}

	profile, err := f.service.CreateProfile(ctx, "owner", "Work Edge", domain.BrowserKindEdge)
	if err != nil {
		t.Fatal(err)
	}

	// Draft task can configure auto-open.
	draftCfg, err := f.service.UpdateTaskAutoOpen(ctx, "owner", draftTask.ID, true, profile.ID)
	if err != nil || !draftCfg.Enabled || draftCfg.ProfileID != profile.ID || draftCfg.ProfileName != "Work Edge" {
		t.Fatalf("draft auto-open=%+v err=%v", draftCfg, err)
	}

	// Enabled without profile_id or with missing profile fails.
	if _, err := f.service.UpdateTaskAutoOpen(ctx, "owner", task.ID, true, ""); browser.Code(err) != "browser_auto_open_invalid" {
		t.Fatalf("empty profile err=%v", err)
	}
	if _, err := f.service.UpdateTaskAutoOpen(ctx, "owner", task.ID, true, "missing"); browser.Code(err) != "browser_profile_not_found" {
		t.Fatalf("missing profile err=%v", err)
	}

	// AutoOpenGrant fails when disabled.
	if _, _, err := f.service.AutoOpenGrant(ctx, "agent:main@t1", task.ID); browser.Code(err) != "browser_auto_open_disabled" {
		t.Fatalf("disabled open err=%v", err)
	}

	// Enable auto-open and verify TaskBrowserState exposes auto_open.
	if _, err := f.service.UpdateTaskAutoOpen(ctx, "owner", task.ID, true, profile.ID); err != nil {
		t.Fatal(err)
	}
	state, err := f.service.TaskBrowserState(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !state.AutoOpen.Enabled || state.AutoOpen.ProfileID != profile.ID || state.AutoOpen.ProfileName != "Work Edge" {
		t.Fatalf("TaskBrowserState.AutoOpen=%+v", state.AutoOpen)
	}

	// First AutoOpenGrant opens shared_window with all 6 capabilities and records audit.
	grant, reused, err := f.service.AutoOpenGrant(ctx, "agent:main@t1", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reused || !grant.SharedWindow || grant.ProfileID != profile.ID {
		t.Fatalf("first auto-open grant=%+v reused=%v", grant, reused)
	}
	for _, capName := range domain.BrowserCapabilities {
		if !slices.Contains(grant.Capabilities, capName) {
			t.Fatalf("missing capability %s in %v", capName, grant.Capabilities)
		}
	}
	audits, err := f.store.BrowserAuditEvents(ctx, "browser_grant.auto_open", 10)
	if err != nil || len(audits) == 0 || audits[0].Data["source"] != "agent_auto_open" {
		t.Fatalf("expected auto_open audit, got %+v err=%v", audits, err)
	}

	// Second AutoOpenGrant idempotently reuses the same grant.
	second, reused2, err := f.service.AutoOpenGrant(ctx, "agent:main@t1", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reused2 || second.ID != grant.ID {
		t.Fatalf("expected idempotent reuse: second=%+v reused=%v want=%s", second, reused2, grant.ID)
	}

	// Disabling preserves last profile_id and keeps active grant alive.
	off, err := f.service.UpdateTaskAutoOpen(ctx, "owner", task.ID, false, "")
	if err != nil || off.Enabled || off.ProfileID != profile.ID {
		t.Fatalf("disable preserving profile=%+v err=%v", off, err)
	}
	stillActive, err := f.service.Grant(ctx, grant.ID)
	if err != nil || stillActive.Status != domain.BrowserGrantStatusActive {
		t.Fatalf("disabling switch must not revoke active grant: %+v err=%v", stillActive, err)
	}

	// Release grant and verify non-window host falls back to exclusive mode.
	if _, err := f.service.RevokeGrant(ctx, "owner", grant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.UpdateTaskAutoOpen(ctx, "owner", task.ID, true, profile.ID); err != nil {
		t.Fatal(err)
	}
	exclusiveSvc := browser.NewService(f.store, nonWindowHost{Host: f.host}, "local")
	exclusiveSvc.SetNowForTest(func() time.Time { return f.now })
	exclusiveGrant, reused3, err := exclusiveSvc.AutoOpenGrant(ctx, "agent:main@t2", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reused3 || exclusiveGrant.SharedWindow {
		t.Fatalf("expected exclusive fallback on non-window host: %+v reused=%v", exclusiveGrant, reused3)
	}
}

func TestServiceAutoOpenPropagatesStoreError(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	profile, err := f.service.CreateProfile(ctx, "owner", "Work Edge", domain.BrowserKindEdge)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.UpdateTaskAutoOpen(ctx, "owner", f.task.ID, true, profile.ID); err != nil {
		t.Fatal(err)
	}
	// Closing the database makes BrowserTaskAutoOpen fail with a non-ErrNoRows
	// store error; AutoOpenGrant must propagate it rather than misreporting
	// browser_auto_open_disabled.
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.service.AutoOpenGrant(ctx, "agent:main@t1", f.task.ID)
	if err == nil {
		t.Fatal("expected error from closed store")
	}
	if browser.Code(err) == "browser_auto_open_disabled" {
		t.Fatalf("store error was misclassified as browser_auto_open_disabled: %v", err)
	}
}

type launchRecorder struct {
	*browsertest.FakeHost
	taskLaunches []string
}

func (h *launchRecorder) OpenForTask(ctx context.Context, profileID, kind string) (browser.HostSession, error) {
	h.taskLaunches = append(h.taskLaunches, profileID)
	return h.Open(ctx, profileID, kind)
}

func TestAutoOpenOnlyMarksFreshTaskLaunch(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	host := &launchRecorder{FakeHost: f.host}
	svc := browser.NewService(f.store, host, "local")
	for _, mode := range []string{"owner", "shared", "exclusive", "auto"} {
		profile, err := svc.CreateProfile(ctx, "owner", mode, "edge")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = svc.UpdateTaskAutoOpen(ctx, "owner", f.task.ID, true, profile.ID); err != nil {
			t.Fatal(err)
		}
		switch mode {
		case "owner":
			_, _, err = svc.StartSession(ctx, "owner", profile.ID)
		case "shared", "exclusive":
			_, err = svc.CreateGrantWithWindow(ctx, "owner", f.task.ID, profile.ID, nil, 0, mode == "shared")
		}
		if err != nil {
			t.Fatal(err)
		}
		grant, reused, err := svc.AutoOpenGrant(ctx, "agent:main", f.task.ID)
		if err != nil || reused != (mode == "shared" || mode == "exclusive") || grant.SharedWindow != (mode != "exclusive") {
			t.Fatalf("mode=%s reused=%v shared=%v err=%v", mode, reused, grant.SharedWindow, err)
		}
		var want []string
		if mode == "auto" {
			want = []string{profile.ID}
		}
		if !slices.Equal(host.taskLaunches, want) {
			t.Fatalf("mode=%s task launches=%v, want %v", mode, host.taskLaunches, want)
		}
		if _, err := svc.RevokeGrant(ctx, "agent:main", grant.ID); err != nil {
			t.Fatal(err)
		}
	}
}
