package hostedapp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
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
		for v := range s.views {
			if v.pendingGrant == expected {
				v.cancel()
			}
		}
		if pending := s.opening; pending != nil && pending.grant == expected {
			pending.cancel()
		}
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
	// Under the instance lock, invalidate even handshakes still in flight.
	s.opens = slices.DeleteFunc(s.opens, func(o TaskOpen) bool { return task == "" || o.TaskID == task })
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

// TaskOpen identifies a successful observation, never a login or a Task
// session. A quick app_close or Turn exit must not cancel an owner joining it.
type TaskOpen struct {
	TaskID   string `json:"task_id"`
	OpenedAt int64  `json:"opened_at_us"`
}

func (o TaskOpen) Fresh() bool {
	age := time.Since(time.UnixMicro(o.OpenedAt))
	return age >= 0 && age < 10*time.Second
}

type TaskResult struct {
	Open     TaskOpen `json:"-"`
	Running  bool     `json:"running"`
	Session  string   `json:"session,omitempty"`
	Next     int64    `json:"next_sequence,omitempty"`
	Frame    []byte   `json:"-"`
	BusyTask string   `json:"-"` // API must check peer visibility before disclosing
}
type taskConnector interface {
	ConnectTask(context.Context, Instance) (Pipe, error)
}

type taskOpening struct {
	task, grant string
	cancel      context.CancelFunc
}

// Only Task views participate. A View is the lease, so a delayed Close can
// remove only its own entry. The slot mutex serializes creation and gestures.
func (m *Manager) taskHolder(s *slot) (*View, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for v := range s.views {
		if v.task != "" {
			return v, v.task
		}
	}
	if s.opening != nil {
		return nil, s.opening.task
	}
	return nil, ""
}

func (m *Manager) TaskCall(ctx context.Context, owner, task, turn, op string, q TaskRequest, active func(context.Context) bool) (TaskResult, error) {
	var result TaskResult
	if task == "" || turn == "" || q.Grant == "" || active == nil || ctx.Err() != nil || !active(ctx) {
		return result, ErrUnknown
	}
	first, slot, err := m.lookup(owner, q.ID)
	if err != nil || first.Phase != "" || first.Grants[task] != q.Grant {
		return result, ErrUnknown
	}
	permitted := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !slot.revoking[q.Grant] && !m.closed
	}
	r, s, err := m.lockRecord(ctx, owner, q.ID, taskOperation)
	if err == ErrBusy {
		_, holder := m.taskHolder(slot)
		current, _, e := m.lookup(owner, q.ID)
		if e != nil || current.Phase != "" || current.Grants[task] != q.Grant || !permitted() {
			return result, ErrUnknown
		}
		return TaskResult{BusyTask: holder}, ErrBusy
	}
	if err != nil {
		return result, err
	}
	defer s.unlockInstance()
	allowed := func() bool { return ctx.Err() == nil && active(ctx) && permitted() }
	if r.Phase != "" || r.Grants[task] != q.Grant || !allowed() {
		return result, ErrUnknown
	}
	view, holder := m.taskHolder(s)
	if view != nil && view.Context.Err() != nil {
		view.Close()
		view, holder = nil, ""
	}
	if holder != "" && (holder != task || view == nil || view.turn != turn) {
		if op != "app_status" {
			return TaskResult{BusyTask: holder}, ErrBusy
		}
		view = nil
	}
	if op == "app_status" {
		if err := passiveCheck(ctx, r); err != nil {
			if err == ErrStopped {
				if view != nil {
					view.Close()
				}
				return result, nil
			}
			return result, err
		}
		driver, err := m.resolve(ctx, r)
		if err != nil {
			return result, err
		}
		result.Running, err = driver.Running(ctx, r.Instance)
		if err != nil {
			return result, err
		}
		if !allowed() {
			return TaskResult{}, ErrUnknown
		}
		if view != nil {
			if result.Running && view.Context.Err() == nil {
				result.Session, result.Next = view.session, view.next
			} else {
				view.Close()
			}
		}
		return result, nil
	}
	newView := op == "app_open" && view == nil
	if newView {
		if s.revision.Load()%2 == 0 {
			s.revision.Add(1)
		}
		life, cancel := context.WithTimeout(m.probeCtx, 30*time.Minute)
		m.mu.Lock()
		s.opening = &taskOpening{task, q.Grant, cancel}
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			s.opening = nil
			m.mu.Unlock()
		}()
		stop := context.AfterFunc(ctx, cancel)
		go watchTurn(life, cancel, active)
		view, err = m.openTask(life, cancel, owner, task, turn, r, s, allowed)
		if !stop() || err != nil || !allowed() || life.Err() != nil {
			cancel()
			if view != nil {
				view.Close()
			}
			if err == nil {
				err = ErrUnknown
			}
			return result, err
		}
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
	if !allowed() {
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
	if !interrupt() || err != nil || result.Frame == nil || view.Context.Err() != nil || !allowed() {
		view.Close()
		if op == "app_action" {
			return TaskResult{}, ErrInterrupted
		}
		return TaskResult{}, ErrStream
	}
	if ack[0] != 1 {
		if newView {
			view.Close()
		}
		return TaskResult{}, ErrBusy
	}
	if op == "app_open" {
		result.Open = TaskOpen{TaskID: task, OpenedAt: time.Now().UnixMicro()}
		// Two successive opens can race the same owner handshake. Keep a
		// bounded window rather than invalidating the first on every open.
		s.opens = slices.DeleteFunc(s.opens, func(o TaskOpen) bool { return !o.Fresh() })
		if len(s.opens) == 16 {
			s.opens = s.opens[1:]
		}
		s.opens = append(s.opens, result.Open)
	}
	return result, nil
}

// The caller holds the lifecycle lock. Share and status never reach here.
func (m *Manager) openTask(life context.Context, cancel context.CancelFunc, owner, task, turn string, r record, s *slot, allowed func() bool) (*View, error) {
	valid := func() bool { return life.Err() == nil && allowed() }
	if !valid() {
		return nil, ErrUnknown
	}
	if _, docker := m.runtime.(Docker); docker && r.Target.Engine == "" {
		return nil, ErrLegacy
	}
	if r.Unstarted {
		r.Unstarted = false
		if err := m.save(r); err != nil {
			return nil, err
		}
	}
	driver, err := m.ensureRunning(life, r, valid)
	if err != nil {
		return nil, err
	}
	if !valid() {
		return nil, ErrUnknown
	}
	connector, ok := driver.(taskConnector)
	if !ok {
		return nil, ErrUpgrade
	}
	timeout := time.AfterFunc(30*time.Second, cancel)
	defer timeout.Stop()
	pipe, err := connector.ConnectTask(life, r.Instance)
	if err != nil {
		return nil, err
	}
	view := &View{Pipe: monitorTaskPipe(pipe, cancel), Context: life, cancel: cancel, manager: m, slot: s, owner: owner, task: task, turn: turn, session: nonce(), next: 1}
	if !valid() {
		view.Close()
		return nil, ErrUnknown
	}
	if !m.admit(view) {
		view.Close()
		return nil, ErrBusy
	}
	var hello [7]byte
	view.Serve(func() { _, err = io.ReadFull(view, hello[:]) })
	if err != nil || string(hello[:]) != "AHA-T1\n" {
		view.Close()
		return nil, ErrUpgrade
	}
	return view, nil
}

// Keep a read pending between gestures so an idle docker exec exit releases
// the session without waiting for another call or sending synthetic input.
type taskPipe struct {
	Pipe
	reader *io.PipeReader
	done   chan struct{}
}

func monitorTaskPipe(pipe Pipe, cancel context.CancelFunc) *taskPipe {
	r, w := io.Pipe()
	p := &taskPipe{pipe, r, make(chan struct{})}
	go func() {
		defer close(p.done)
		_, err := io.Copy(w, pipe)
		w.CloseWithError(err)
		cancel()
	}()
	return p
}
func (p *taskPipe) Read(data []byte) (int, error) { return p.reader.Read(data) }
func (p *taskPipe) Close() error {
	p.reader.Close()
	return p.Pipe.Close()
}
func (p *taskPipe) Wait() error {
	<-p.done
	if w, ok := p.Pipe.(interface{ Wait() error }); ok {
		return w.Wait()
	}
	return nil
}

func watchTurn(ctx context.Context, cancel context.CancelFunc, active func(context.Context) bool) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !active(ctx) {
				cancel()
				return
			}
		}
	}
}
