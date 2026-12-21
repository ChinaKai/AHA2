package browser

import "testing"

func TestBrowserViewAcceptsOnlyCompleteGestures(t *testing.T) {
	x, y := 25, 40
	for _, kind := range []string{"down", "down2", "move", "up"} {
		action := HostAction{Kind: kind, X: &x, Y: &y, viewID: "view-test"}
		if _, err := normalizeAction(action, true); Code(err) != "browser_action_invalid" {
			t.Fatalf("standalone %s accepted: %v", kind, err)
		}
	}
	for _, action := range []HostAction{
		{Kind: "click", X: &x, Y: &y},
		{Kind: "second_click", X: &x, Y: &y},
		{Kind: "drag", X: &x, Y: &y, ToX: &y, ToY: &x},
	} {
		action.viewID = "view-test"
		if _, err := normalizeAction(action, true); err != nil {
			t.Fatal(err)
		}
	}
}
