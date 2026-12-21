package browser

import (
	"bytes"
	"testing"
)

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

func TestBrowserViewFrameDocumentHeader(t *testing.T) {
	v := View{bindDocument: true}
	frame := []byte{0, 0, 0, 2, 5, 0, 3, 32, 0, 0, 0, 42, 255, 216}
	stream := bytes.NewReader(append(append([]byte(nil), frame...), frame...))
	for i := 0; i < 2; i++ {
		got, err := v.ReadFrame(stream)
		if err != nil || !bytes.Equal(frame, got) {
			t.Fatalf("frame %d: %x %v", i, got, err)
		}
	}
	frame[11] = 0
	for _, bad := range [][]byte{frame, frame[:10]} {
		if _, err := v.ReadFrame(bytes.NewReader(bad)); err == nil {
			t.Fatal("missing document identity accepted")
		}
	}
	for _, bad := range []uint64{0, 1 << 32} {
		v.id = "test"
		err := v.Input(t.Context(), "owner", HostAction{Kind: "text", Text: "x"}.WithDocument(bad), 100, 100)
		if Code(err) != "browser_action_invalid" {
			t.Fatalf("bad input epoch %d: %v", bad, err)
		}
	}
}

func TestBrowserViewRejectsInvalidPaste(t *testing.T) {
	x := 1
	paste := HostAction{Kind: "paste", Text: "one\ntwo"}
	for _, a := range []HostAction{
		paste.WithViewport(900, 600), paste.WithDocument(1),
		{Kind: "paste", Text: "x\r", documentEpoch: 1, width: 900, height: 600},
		{Kind: "paste", Text: "x\x00", documentEpoch: 1, width: 900, height: 600},
		{Kind: "paste", Text: "x\x7f", documentEpoch: 1, width: 900, height: 600},
		{Kind: "paste", Text: "x", X: &x, Y: &x, documentEpoch: 1, width: 900, height: 600},
		{Kind: "text", Text: "a\nb", documentEpoch: 1, width: 900, height: 600},
	} {
		if _, err := normalizeAction(a, true); Code(err) != "browser_action_invalid" {
			t.Errorf("accepted invalid %s", a.Kind)
		}
	}
}

func TestBrowserViewEditorHeaderAndScope(t *testing.T) {
	v := View{bindDocument: true, bindEditor: true}
	frame := []byte{0, 0, 0, 2, 5, 0, 3, 32, 0, 0, 0, 42, 0, 0, 0, 3, 255, 216}
	stream := bytes.NewReader(append(append([]byte(nil), frame...), frame...))
	for i := 0; i < 2; i++ {
		got, err := v.ReadFrame(stream)
		if err != nil || !bytes.Equal(got, frame) {
			t.Fatalf("frame %d: %x %v", i, got, err)
		}
	}
	if _, err := v.ReadFrame(bytes.NewReader(frame[:14])); err == nil {
		t.Fatal("incomplete editor header")
	}
	a := HostAction{Kind: "text", Text: "q"}.WithDocument(42).WithEditor(3).WithViewport(1280, 800)
	if got, err := normalizeAction(a, true); err != nil || got.editorID != 3 {
		t.Fatalf("lost editor binding: %v", err)
	}
	if _, err := normalizeAction(a, false); Code(err) != "browser_action_invalid" {
		t.Fatal("agent received editor access")
	}
	x := 1
	for _, bad := range []HostAction{a.WithViewport(0, 0), a.WithDocument(0),
		{Kind: "click", X: &x, Y: &x, editorID: 3, documentEpoch: 42, width: 1280, height: 800},
		{Kind: "paste", Text: "q", editorID: 3, documentEpoch: 42, width: 1280, height: 800},
		{Kind: "key", Keys: []string{"Enter"}, editorID: 3, documentEpoch: 42, width: 1280, height: 800},
	} {
		if _, err := normalizeAction(bad, true); Code(err) != "browser_action_invalid" {
			t.Fatalf("unexpected editor binding on %s", bad.Kind)
		}
	}
}
