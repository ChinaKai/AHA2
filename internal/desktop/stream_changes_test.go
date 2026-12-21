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
	if capture().ID != "" || p.last.Quality != 80 {
		t.Fatal("must verify the quiet interval at negotiated quality")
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

func TestStreamRefinementNeedsRepeatedValidSamples(t *testing.T) {
	p := &staticStreamFixture{frame: Observation{Surface: "same", Width: 1920, Height: 1080}}
	m := New(p)
	now := time.Now()
	m.now = func() time.Time { return now }
	session := shareForeground(t, m, "stream-change", "w1")
	const actor = "owner:slow"
	release, err := m.RegisterStream(session.TaskID, session.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var changes StreamChanges
	active := FrameOptions{MaxWidth: 1440, MaxHeight: 810, Quality: 76}
	sample := func(elapsed time.Duration, image string, refined, send bool) {
		t.Helper()
		now = now.Add(elapsed)
		p.frame.Image = image
		frame, err := m.ObserveStreamUpdate(context.Background(), session.TaskID, session.ID, actor, active, &changes)
		if err != nil {
			t.Fatal(err)
		}
		expected := active
		if refined {
			expected = FrameOptions{MaxWidth: 1920, MaxHeight: 1080, Quality: 85}
		}
		if p.last.MaxWidth != expected.MaxWidth || p.last.MaxHeight != expected.MaxHeight || p.last.Quality != expected.Quality {
			t.Errorf("image %s after %v: requested %dx%d/%d, want %dx%d/%d", image, elapsed, p.last.MaxWidth, p.last.MaxHeight, p.last.Quality, expected.MaxWidth, expected.MaxHeight, expected.Quality)
		}
		if (frame.ID != "") != send {
			t.Errorf("image %s after %v: expected send=%t", image, elapsed, send)
		}
	}
	for _, image := range []string{"YQ==", "Yg==", "Yw==", "ZA==", "ZQ=="} {
		sample(600*time.Millisecond, image, false, true)
	}
	// Time without observations and a single repeat do not prove inactivity.
	sample(600*time.Millisecond, "ZQ==", false, false)
	sample(600*time.Millisecond, "Zg==", false, true)
	for range 5 {
		sample(100*time.Millisecond, "Zg==", false, false)
	}
	sample(100*time.Millisecond, "Zg==", true, true)
	sample(600*time.Millisecond, "Zg==", true, false)
	// The first changed image can already be in the idle tier. Subsequent
	// captures must immediately return to the negotiated rate and geometry.
	sample(600*time.Millisecond, "Zw==", true, true)
	for _, image := range []string{"aA==", "aQ==", "ag=="} {
		sample(600*time.Millisecond, image, false, true)
	}
}
