package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/browser/browsertest"
	"github.com/ChinaKai/AHA2/internal/desktop"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
	"github.com/ChinaKai/AHA2/internal/store"
)

func retireResourceChannel(t *testing.T, f *browserAPIFixture, task domain.Task) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	owner, err := f.store.PrimaryOwnerID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "resource-test", ProviderKey: "resource-test", ManifestVersion: 1,
		ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1,
	}
	if err := f.store.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{
		ID: "resource-channel", PluginID: plugin.ID, OwnerID: owner, Name: "Fixture", Status: "ready", Revision: 1,
		HostProjectID: task.ProjectID, HostWorkspaceID: task.WorkspaceID, CreatedAt: now, UpdatedAt: now,
	}
	if err := f.store.CreateChannelInstance(ctx, instance, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.RetireChannelInstance(ctx, instance.ID, owner, 1, now); err != nil {
		t.Fatal(err)
	}
}

func TestTaskResourceRelease(t *testing.T) {
	for _, op := range []string{"complete", "pet_complete", "cancel", "task", "batch", "workspace", "project", "pet_project", "retire", "failed"} {
		t.Run(op, func(t *testing.T) {
			ctx := context.Background()
			screen := desktop.New(&desktopFixture{})
			defer screen.Close()
			terminals := hardware.NewManager(nil)
			defer terminals.Close()
			f := newResourceAPIFixture(t, browsertest.New(), screen, terminals)
			task := f.task
			if op == "pet_complete" || op == "cancel" {
				assistant, err := f.store.EnsureOwnerAssistant(ctx, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				if err := f.store.UpdateOwnerPetPermissions(ctx, assistant.ID, true, true, false, false, false, true, false, false, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if op == "cancel" || op == "batch" {
				task.ID = domain.NewID("task")
				task.TaskWorkspacePath = ""
				task.Status = domain.TaskDraft
				if err := f.store.CreateTask(ctx, task); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := screen.OpenWithMode(ctx, task.ID, "fixture", "foreground", true); err != nil {
				t.Fatal(err)
			}
			profile, err := f.service.CreateProfile(ctx, "owner", "Test", "edge")
			if err != nil {
				t.Fatal(err)
			}
			shared := op == "pet_complete" || op == "workspace" || op == "retire"
			grant, err := f.service.CreateGrantWithWindow(ctx, "owner", task.ID, profile.ID, nil, 0, shared)
			if err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			connect := hardware.ConnectRequest{
				TaskID: task.ID, HardwareID: "test-board", Transport: "network",
				Group: domain.HardwareGroup{Mode: "network", Network: domain.HardwareNetworkConfig{
					Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Protocol: "raw",
				}},
			}
			if _, err := terminals.Connect(ctx, connect); err != nil {
				t.Fatal(err)
			}
			connect.TaskID = "other"
			connect.ReadOnly = true
			if _, err := terminals.Connect(ctx, connect); err != nil {
				t.Fatal(err)
			}
			if !terminals.Status(task.ID, "test-board", "network", false).Connected {
				t.Fatal("fixture did not connect")
			}
			request := func(method, path string) {
				t.Helper()
				resp, body := f.do(t, method, "/api/v1/"+path, nil)
				if resp.StatusCode != 200 {
					t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, body)
				}
			}
			if _, err := f.store.AppendEvent(ctx, domain.Event{ID: domain.NewID("evt"), AggregateType: "task", AggregateID: task.ID, Type: "reply"}); err != nil {
				t.Fatal(err)
			}
			deleted := false
			switch op {
			case "complete":
				request("POST", "tasks/"+task.ID+"/complete")
			case "pet_complete":
				_, err = f.app.PetCompleteTaskWithDecision(ctx, task.ID, "skipped", "fixture only", "")
			case "cancel":
				_, err = f.app.PetCancelDraftTask(ctx, task.ID, "fixture only")
			case "task":
				deleted = true
				request("DELETE", "tasks/"+task.ID)
			case "batch":
				deleted = true
				target := store.TaskDeleteTarget{ID: task.ID, Status: task.Status, UpdatedAt: task.UpdatedAt.UTC().Format(time.RFC3339Nano)}
				resp, body := f.do(t, "POST", "/api/v1/tasks/batch-delete", map[string]any{
					"scope": store.TaskDeleteScope{ProjectID: task.ProjectID}, "targets": []store.TaskDeleteTarget{target},
				})
				if resp.StatusCode != 202 {
					t.Fatalf("bulk delete: %d %v", resp.StatusCode, body)
				}
				for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
					resp, body = f.do(t, "GET", "/api/v1/tasks/batch-delete/job", nil)
					job, _ := body["job"].(map[string]any)
					if resp.StatusCode != 200 || job == nil || time.Now().After(deadline) {
						t.Fatalf("bulk delete job: %d %v", resp.StatusCode, body)
					}
					if job["status"] != "running" {
						if job["status"] != "completed" || job["deleted"] != float64(1) {
							t.Fatalf("bulk delete job: %v", job)
						}
						break
					}
				}
			case "workspace":
				deleted = true
				request("DELETE", "workspaces/"+task.WorkspaceID)
			case "project":
				deleted = true
				request("DELETE", "projects/"+task.ProjectID)
			case "pet_project":
				deleted = true
				err = f.store.DeleteProjectWithSyncTombstone(ctx, task.ProjectID)
			case "retire":
				retireResourceChannel(t, f, task)
			case "failed":
				err = f.store.UpdateTaskStatus(ctx, task.ID, task.Status, domain.TaskFailed, time.Now().UTC().Format(time.RFC3339Nano), "")
			}
			if err != nil {
				t.Fatal(err)
			}
			if screen.Status(task.ID).Session != nil {
				t.Fatal("desktop still shared")
			}
			if terminals.Status(task.ID, "test-board", "network", false).Status != "disconnected" || !terminals.Status("other", "test-board", "network", true).Connected {
				t.Fatal("wrong terminal attachments after release")
			}
			row, err := f.store.BrowserTaskGrant(ctx, grant.ID)
			if deleted {
				if events, err := f.store.EventsAfter(ctx, "task", task.ID, 0, 1); err != nil || len(events) != 0 {
					t.Fatalf("events after %s: %d, err=%v", op, len(events), err)
				}
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("grant did not cascade: %v", err)
				}
			} else if err != nil || row.RevokedAt.IsZero() {
				t.Fatalf("grant not revoked: %v", err)
			}
			host, err := f.host.Session(ctx, profile.ID)
			if err != nil || len(host.WindowGrants) != 0 || !shared && host.Fence != "released:"+grant.ID {
				t.Fatalf("browser host still holds grant: %v", err)
			}
		})
	}
}

func TestDesktopStaleOrActiveHolder(t *testing.T) {
	ctx := context.Background()
	screen := desktop.New(&desktopFixture{})
	defer screen.Close()
	f := newResourceAPIFixture(t, browsertest.New(), screen, nil)
	for _, state := range []string{"active", "completed", "deleted", "retired"} {
		t.Run(state, func(t *testing.T) {
			holder := createHardwareAPITask(t, f.store)
			switch state {
			case "completed":
				if err := f.app.CompleteTask(ctx, holder.ID); err != nil {
					t.Fatal(err)
				}
			case "deleted":
				if err := f.store.DeleteTask(ctx, holder.ID); err != nil {
					t.Fatal(err)
				}
			case "retired":
				retireResourceChannel(t, f, holder)
			}
			// Recreate a stale in-memory share after the lifecycle callback has run.
			session, err := screen.OpenWithMode(ctx, holder.ID, "fixture", "foreground", true)
			if err != nil {
				t.Fatal(err)
			}
			defer screen.Revoke(holder.ID)
			defer screen.Revoke(f.task.ID)
			resp, body := f.do(t, "POST", "/api/v1/tasks/"+f.task.ID+"/desktop/session", map[string]any{"mode": "foreground", "window_id": "fixture", "confirm_foreground": true})
			if state == "active" {
				expected := map[string]any{"task_id": holder.ID, "task_code": holder.Code, "task_title": holder.Title}
				if resp.StatusCode != 409 || body["error"] != "desktop_foreground_in_use" || !reflect.DeepEqual(body["occupied_by"], expected) || len(body) != 3 {
					t.Fatalf("unexpected conflict: %d %#v", resp.StatusCode, body)
				}
				if current := screen.Status(holder.ID).Session; current == nil || current.ID != session.Session.ID {
					t.Fatal("replaced a live share")
				}
			} else if resp.StatusCode != 201 || screen.Status(holder.ID).Session != nil || screen.Status(f.task.ID).Session == nil {
				t.Fatalf("failed to recover: %d %#v", resp.StatusCode, body)
			}
		})
	}
}

func TestTaskCompletionSurvivesBrowserHostFailure(t *testing.T) {
	ctx := context.Background()
	f := newBrowserAPIFixture(t, browsertest.New())
	profile, err := f.service.CreateProfile(ctx, "owner", "Offline", "edge")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := f.service.CreateGrant(ctx, "owner", f.task.ID, profile.ID, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.host.Unavailable = true
	if err := f.app.CompleteTask(ctx, f.task.ID); err != nil {
		t.Fatal(err)
	}
	f.host.Unavailable = false
	task, err := f.store.Task(ctx, f.task.ID)
	if err != nil || task.Status != domain.TaskCompleted {
		t.Fatalf("completion lost: %v", err)
	}
	if _, err := f.service.Tabs(ctx, grant.ID); browser.Code(err) != "browser_grant_revoked" {
		t.Fatalf("ended task could still use grant: %v", err)
	}
	if _, err := f.service.CreateGrant(ctx, "owner", task.ID, profile.ID, nil, 0); browser.Code(err) != "browser_task_ended" {
		t.Fatalf("ended task could recreate grant: %v", err)
	}
	other := createHardwareAPITask(t, f.store)
	next, err := f.service.CreateGrant(ctx, "owner", other.ID, profile.ID, nil, 0)
	if err != nil {
		t.Fatalf("new grant blocked after host recovery: %v", err)
	}
	old, err := f.store.BrowserTaskGrant(ctx, grant.ID)
	if err != nil || old.RevokedAt.IsZero() {
		t.Fatalf("previous grant still active: %v", err)
	}
	if err := f.service.RevokeTaskGrants(ctx, task.ID, nil); err != nil {
		t.Fatal(err)
	}
	if f.host.Fences[profile.ID] != next.ID {
		t.Fatal("repeated cleanup disturbed the new grant")
	}
}
