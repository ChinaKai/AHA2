package desktop

import (
	"context"
	"testing"
	"time"
)

type staticStreamFixture struct {
	foregroundFixture
	last  FrameOptions
	frame Observation
}

func (p *staticStreamFixture) ObservePreview(_ context.Context, _ Window, options FrameOptions) (Observation, error) {
	p.last = options
	return p.frame, nil
}

func TestStreamChangesPreserveReceiptsAndRefreshAfterInput(t *testing.T) {
	p := &staticStreamFixture{frame: Observation{Surface: "s", Width: 1920, Height: 1080, Image: "YQ==", InputActions: []string{"click"}}}
	m := New(p)
	now := time.Now()
	m.now = func() time.Time { return now }
	s := shareForeground(t, m, "t", "w1")
	const actor = "owner:v"
	release, err := m.RegisterStream("t", s.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var c StreamChanges
	options := FrameOptions{MaxWidth: 1600, MaxHeight: 900, Quality: 80}
	capture := func() Observation {
		t.Helper()
		o, err := m.ObserveStreamUpdate(context.Background(), "t", s.ID, actor, options, &c)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	first := capture()
	if first.ID == "" || p.last.Quality != 80 {
		t.Fatal("missing initial preview")
	}
	for range 70 {
		now = now.Add(6 * time.Millisecond)
		if capture().ID != "" {
			t.Fatal("static frame resent")
		}
	}
	if len(m.sessions["t"].observed[actor]) != 1 {
		t.Fatal("idle probes consumed frame history")
	}
	now = now.Add(100 * time.Millisecond)
	if capture().ID == "" || p.last.MaxWidth != 1920 || p.last.MaxHeight != 1080 || p.last.Quality != 85 {
		t.Fatal("idle text refresh missing")
	}
	for range 20 {
		now = now.Add(100 * time.Millisecond)
		if capture().ID != "" || p.last.Quality != 85 {
			t.Fatal("refined image oscillated")
		}
	}
	now = now.Add(time.Second)
	if capture().ID == "" {
		t.Fatal("unchanged stream needs a fresh receipt")
	}
	wake := m.StreamInputFinished("t", s.ID, s.Revision)
	_, err = m.Act(context.Background(), "t", "owner", ActionRequest{SessionID: s.ID, Revision: s.Revision, ObservationID: first.ID, ViewID: "v", ActionID: "click", Action: Action{Kind: "click", X: 1, Y: 2}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("input did not wake capture")
	}
	if capture().ID == "" || p.last.Quality != 80 {
		t.Fatal("action needs a new frame at active quality")
	}
	p.frame.Surface = "new"
	if capture().ID == "" {
		t.Fatal("replacement surface suppressed")
	}
	p.frame.ControlError = "desktop_foreground_changed"
	if o := capture(); o.ID == "" || len(o.InputActions) != 0 {
		t.Fatal("access change was hidden")
	}
	p.frame.ControlError = ""
	options = FrameOptions{MaxWidth: 640, MaxHeight: 360, Quality: 45}
	if capture().ID == "" {
		t.Fatal("profile change hidden")
	}
	now = now.Add(time.Second)
	if capture().ID != "" || p.last.MaxWidth != 640 || p.last.Quality != 45 {
		t.Fatal("weak network upgraded on idle")
	}
	p.frame.Image = "Yg=="
	if capture().ID == "" {
		t.Fatal("changed pixels skipped")
	}
}
