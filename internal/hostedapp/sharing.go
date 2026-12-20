package hostedapp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var ErrUpgrade = errors.New("app_rebuild_required")
var ErrReplay = errors.New("app_stale_action")
var ErrInterrupted = errors.New("app_input_uncertain")

func nonce() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type Shared struct {
	Instance
	Grant    string `json:"grant,omitempty"`
	Location string `json:"location,omitempty"`
}

// SharedApps is metadata only. Never probe unrelated engines or return
// unshared instance IDs, other Tasks' grants, or host details to a Task.
func (m *Manager) SharedApps(owner, task string, ownerView bool) ([]Shared, error) {
	out := []Shared{}
	if task == "" || owner == "" || m.dir == "" {
		return nil, ErrUnknown
	}
	entries, err := os.ReadDir(m.dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, ErrStorage
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		r, _, err := m.lookup(owner, strings.TrimSuffix(e.Name(), ".json"))
		if err != nil || r.Phase != "" {
			continue
		}
		g := r.Grants[task]
		if g == "" && !ownerView {
			continue
		}
		a := Shared{Instance: r.Instance, Grant: g}
		if ownerView {
			a.Location = r.Target.name()
		}
		out = append(out, a)
	}
	return out, nil
}

func (m *Manager) SetShare(owner, task, id string, enable bool, expected string) error {
	if task == "" {
		return ErrInvalid
	}
	initial, s, err := m.lookup(owner, id)
	if err != nil {
		return err
	}
	// Block new admissions before waiting for a running gesture to finish.
	// A stale revoke must never disconnect a newer grant.
	if !enable {
		if expected == "" || initial.Grants[task] != expected {
			return ErrConflict
		}
		m.mu.Lock()
		if s.revoking == nil {
			s.revoking = map[string]bool{}
		}
		if s.revoking[expected] {
			m.mu.Unlock()
			return ErrBusy
		}
		s.revoking[expected] = true
		m.mu.Unlock()
		defer func() { m.mu.Lock(); delete(s.revoking, expected); m.mu.Unlock() }()
	}
	s.Lock()
	defer s.Unlock()
	r, _, err := m.lookup(owner, id)
	if err != nil {
		return err
	}
	if r.Phase != "" || r.Grants[task] != expected {
		return ErrConflict
	}
	if enable {
		if _, docker := m.runtime.(Docker); docker && r.Target.Engine == "" {
			return ErrLegacy
		}
		if expected != "" {
			return ErrConflict
		}
		if r.Grants == nil {
			r.Grants = make(map[string]string)
		}
		r.Grants[task] = nonce()
	} else {
		delete(r.Grants, task)
	}
	if err = m.save(r); err != nil {
		return err
	}
	if !enable {
		m.closeMatching(s, task)
	}
	return nil
}

func (m *Manager) closeMatching(s *slot, task string) {
	m.mu.Lock()
	var views []*View
	for v := range s.views {
		if task == "" || v.task == task {
			views = append(views, v)
		}
	}
	m.mu.Unlock()
	for _, v := range views {
		v.Close()
	}
}

type Gesture struct {
	Type  string `json:"type"`
	X     *int   `json:"x,omitempty"`
	Y     *int   `json:"y,omitempty"`
	Code  int    `json:"code,omitempty"`
	Text  string `json:"text,omitempty"`
	Ctrl  bool   `json:"ctrl,omitempty"`
	Shift bool   `json:"shift,omitempty"`
	Alt   bool   `json:"alt,omitempty"`
}

func (g Gesture) valid() bool {
	pos := g.X != nil && g.Y != nil && *g.X >= 0 && *g.X < 1280 && *g.Y >= 0 && *g.Y < 800
	if g.Type != "key" && (g.Ctrl || g.Shift || g.Alt) {
		return false
	}
	if g.Type != "text" && g.Text != "" {
		return false
	}
	if g.Type != "move" && g.Type != "click" && (g.X != nil || g.Y != nil) {
		return false
	}
	switch g.Type {
	case "move":
		return pos && g.Code == 0
	case "click":
		return pos && g.Code >= 1 && g.Code <= 5
	case "key":
		return g.Code >= 9 && g.Code <= 135
	case "text":
		return g.Code == 0 && g.Text != "" && utf8.ValidString(g.Text) && utf8.RuneCountInString(g.Text) <= 64 && strings.IndexFunc(g.Text, unicode.IsControl) < 0
	}
	return false
}

type TaskRequest struct {
	ID       string   `json:"id"`
	Grant    string   `json:"grant"`
	Session  string   `json:"session,omitempty"`
	Sequence int64    `json:"sequence,omitempty"`
	Gesture  *Gesture `json:"gesture,omitempty"`
}
type TaskResult struct {
	Running bool   `json:"running"`
	Session string `json:"session,omitempty"`
	Next    int64  `json:"next_sequence,omitempty"`
	Frame   []byte `json:"-"`
}
type taskConnector interface {
	ConnectTask(context.Context, Instance) (Pipe, error)
}

// TaskCall cannot start/stop containers. The authenticated owner opens
// the instance when sharing. Requests are scoped to one Turn and grant.
func (m *Manager) TaskCall(ctx context.Context, owner, task, turn, op string, q TaskRequest, active func(context.Context) bool) (TaskResult, error) {
	var result TaskResult
	if task == "" || turn == "" || q.Grant == "" || active == nil {
		return result, ErrUnknown
	}
	// Check before acquiring the slot too, so a busy unshared app is invisible.
	first, _, err := m.lookup(owner, q.ID)
	if err != nil || first.Grants[task] != q.Grant {
		return result, ErrUnknown
	}
	r, s, err := m.lockRecord(owner, q.ID, false)
	if err != nil {
		return result, err
	}
	defer s.unlockInstance()
	if r.Phase != "" || r.Grants[task] != q.Grant || !active(ctx) {
		return result, ErrUnknown
	}
	permitted := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !s.revoking[q.Grant] && !m.closed
	}
	if !permitted() {
		return result, ErrUnknown
	}
	m.mu.Lock()
	var view *View
	for v := range s.views {
		if v.task == task && v.turn == turn && v.Context.Err() == nil {
			view = v
			break
		}
	}
	m.mu.Unlock()
	if op == "app_status" || op == "app_open" && view == nil {
		driver, err := m.resolve(ctx, r)
		if err != nil {
			return result, err
		}
		result.Running, err = driver.Running(ctx, r.Instance)
		if err != nil {
			return result, err
		}
		if op == "app_status" {
			if view != nil {
				result.Session, result.Next = view.session, view.next
			}
			return result, nil
		}
		if !result.Running {
			return result, ErrStopped
		}
		connector, ok := driver.(taskConnector)
		if !ok {
			return result, ErrUpgrade
		}
		life, cancel := context.WithTimeout(m.probeCtx, 30*time.Minute)
		stop := context.AfterFunc(ctx, cancel)
		pipe, err := connector.ConnectTask(life, r.Instance)
		if err != nil {
			stop()
			cancel()
			return result, err
		}
		view = &View{Pipe: pipe, Context: life, cancel: cancel, manager: m, slot: s, owner: owner, task: task, turn: turn, session: nonce(), next: 1}
		if !m.admit(view) {
			stop()
			view.Close()
			return result, ErrStopped
		}
		var hello [7]byte
		view.Serve(func() { _, err = io.ReadFull(view, hello[:]) })
		if !stop() || err != nil || string(hello[:]) != "AHA-T1\n" || !active(ctx) {
			view.Close()
			return result, ErrUpgrade
		}
		go view.watchTurn(active)
	}
	if view == nil || op != "app_open" && q.Session != view.session {
		return result, ErrUnknown
	}
	if op == "app_close" {
		view.Close()
		return result, nil
	}
	event := Gesture{Type: "observe"}
	switch op {
	case "app_open", "app_observe":
	case "app_action":
		if q.Gesture == nil || !q.Gesture.valid() {
			return result, ErrInvalid
		}
		if q.Sequence != view.next {
			return result, ErrReplay
		}
		view.next++
		event = *q.Gesture
	default:
		return result, ErrInvalid
	}
	if !active(ctx) || !permitted() {
		view.Close()
		return result, ErrUnknown
	}
	result.Running, result.Session, result.Next = true, view.session, view.next
	var ack [1]byte
	// Bound the time a stalled guest can delay owner revocation.
	gestureCtx, cancelGesture := context.WithTimeout(ctx, 5*time.Second)
	defer cancelGesture()
	interrupt := context.AfterFunc(gestureCtx, view.Interrupt)
	view.Serve(func() {
		if err = json.NewEncoder(view).Encode(event); err != nil {
			return
		}
		if _, err = io.ReadFull(view, ack[:]); err != nil {
			return
		}
		result.Frame, err = ReadFrame(view)
	})
	if !interrupt() || err != nil || result.Frame == nil || view.Context.Err() != nil || !active(ctx) || !permitted() {
		view.Close()
		if op == "app_action" {
			return TaskResult{}, ErrInterrupted
		}
		return TaskResult{}, ErrStream
	}
	if ack[0] != 1 {
		return TaskResult{}, ErrBusy
	}
	return result, nil
}

func (v *View) watchTurn(active func(context.Context) bool) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-v.Context.Done():
			return
		case <-tick.C:
			if !active(v.Context) {
				v.Close()
				return
			}
		}
	}
}
