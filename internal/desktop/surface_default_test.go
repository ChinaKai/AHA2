package desktop

import (
	"context"
	"testing"
)

// Whole-desktop and window shares expose no elements. An omitted element ID
// addresses the shared surface; every observation and revision check remains.
func TestActOmittedElementIDUsesSurfaceForWindowAndDesktop(t *testing.T) {
	for _, target := range []string{"w1", "new-desktop"} {
		t.Run(target, func(t *testing.T) {
			var got []Action
			provider := &fakeProvider{act: func(_ context.Context, _ Window, action Action) error {
				got = append(got, action)
				return nil
			}}
			manager := New(provider)
			session := share(t, manager, "task", target)
			session.Revision = manager.Status("task").Session.Revision
			if _, err := manager.Control("task", session.ID, session.Revision, "agent"); err != nil {
				t.Fatal(err)
			}
			session = *manager.Status("task").Session
			if _, err := manager.Claim(context.Background(), "task", session.ID, session.Revision, "turn", func(Window) error { return nil }); err != nil {
				t.Fatal(err)
			}
			actions := []Action{
				{Kind: "move", X: 5, Y: 6},
				{Kind: "click", X: 10, Y: 11, Button: "right"},
				{Kind: "double_click", X: 12, Y: 13},
				{Kind: "drag", X: 1, Y: 2, EndX: 700, EndY: 500},
				{Kind: "scroll", X: 20, Y: 30, DeltaY: -240},
				{Kind: "key", Keys: []string{"CTRL", "L"}},
				{Kind: "text", Value: "hello"},
				{Kind: "focus"},
			}
			for _, action := range actions {
				request := observe(t, manager, session, "agent:turn")
				request.Action = action
				if _, err := manager.Act(context.Background(), "task", "agent:turn", request); err != nil {
					t.Fatalf("%s: %v", action.Kind, err)
				}
			}
			if len(got) != len(actions) {
				t.Fatalf("provider saw %d actions, want %d", len(got), len(actions))
			}
			for i, action := range got {
				want := actions[i]
				want.ElementID = SurfaceElementID
				if action.Kind != want.Kind || action.ElementID != want.ElementID || action.X != want.X || action.Y != want.Y ||
					action.EndX != want.EndX || action.EndY != want.EndY || action.DeltaY != want.DeltaY {
					t.Fatalf("action %d = %#v, want %#v", i, action, want)
				}
			}

			// Explicit element IDs are still checked against the observation.
			request := observe(t, manager, session, "agent:turn")
			request.ElementID = "window-id"
			_, err := manager.Act(context.Background(), "task", "agent:turn", request)
			wantError(t, err, "element_not_found")
			// Omitting the element ID does not relax staleness, replay or revision checks.
			request.ElementID = ""
			_, err = manager.Act(context.Background(), "task", "agent:turn", ActionRequest{SessionID: session.ID, Revision: session.Revision,
				ObservationID: "missing", Action: Action{Kind: "focus"}})
			wantError(t, err, "stale_observation")
			_, err = manager.Act(context.Background(), "task", "agent:turn", ActionRequest{SessionID: session.ID, Revision: session.Revision + 1,
				ObservationID: request.ObservationID, Action: Action{Kind: "focus"}})
			wantError(t, err, "stale_session")
			_, err = manager.Act(context.Background(), "task", "agent:turn", ActionRequest{SessionID: session.ID, Revision: session.Revision,
				ObservationID: request.ObservationID, Action: Action{Kind: "click", X: 800, Y: 10}})
			wantError(t, err, "invalid_coordinates")
			if int(provider.calls.Load()) != len(actions) {
				t.Fatalf("rejected requests reached provider: %d", provider.calls.Load())
			}
		})
	}
}
