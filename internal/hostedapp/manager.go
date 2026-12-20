// Package hostedapp manages local, owner-only applications. It is independent
// of task grants, shared browsers and the host desktop.
package hostedapp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalid  = errors.New("app_invalid")
	ErrUnknown  = errors.New("app_not_found")
	ErrStorage  = errors.New("app_storage")
	ErrBusy     = errors.New("app_busy")
	ErrStopped  = errors.New("app_stopped")
	ErrDocker   = errors.New("app_docker")
	ErrArch     = errors.New("app_arch")
	ErrBuild    = errors.New("app_build")
	ErrConflict = errors.New("app_ownership")
	ErrCleanup  = errors.New("app_cleanup")
	ErrLaunch   = errors.New("app_launch")
	ErrStream   = errors.New("app_stream")
)

type Instance struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Template string `json:"template"`
}

type record struct {
	Instance
	Owner    string `json:"owner"`
	Prepared bool   `json:"prepared"`
}

type Status struct {
	Instance
	State   string `json:"state"`
	Problem string `json:"problem,omitempty"`
}

// Close must interrupt both directions without waiting for the child process.
// If the pipe also implements Wait, View calls it only after both pumps exit.
type Pipe interface {
	io.Reader
	io.Writer
	io.Closer
}

type Runtime interface {
	Location() string
	Running(context.Context, Instance) (bool, error)
	Prepare(context.Context, Instance, bool) error
	Start(context.Context, Instance) error
	Stop(context.Context, Instance) error
	Connect(context.Context, Instance) (Pipe, error)
}

type slot struct {
	sync.Mutex
	changing atomic.Bool
	view     *View // protected by Manager.mu, independently of lifecycle locking
}

type Manager struct {
	dir     string
	runtime Runtime
	mu      sync.Mutex
	slots   map[string]*slot
	closed  bool
}

func New(dataDir string, driver Runtime) *Manager {
	if driver == nil {
		driver = Docker{}
	}
	if dataDir != "" {
		dataDir = filepath.Join(dataDir, "hosted-apps")
	}
	return &Manager{dir: dataDir, runtime: driver, slots: make(map[string]*slot)}
}

func (m *Manager) Location() string { return m.runtime.Location() }

var validID = regexp.MustCompile("^[0-9a-f]{32}$")

func valid(i Instance) bool {
	return validID.MatchString(i.ID) && (i.Template == "editor" || i.Template == "wechat") &&
		i.Name != "" && utf8.RuneCountInString(i.Name) <= 64 && strings.IndexFunc(i.Name, unicode.IsControl) < 0
}

func (m *Manager) save(r record) error {
	if m.dir == "" || os.MkdirAll(m.dir, 0700) != nil {
		return ErrStorage
	}
	f, err := os.CreateTemp(m.dir, ".instance-")
	if err != nil {
		return ErrStorage
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(r)
	if err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil || os.Rename(f.Name(), filepath.Join(m.dir, r.ID+".json")) != nil {
		return ErrStorage
	}
	return nil
}

func (m *Manager) Create(owner, name, template string) (Instance, error) {
	var id [16]byte
	rand.Read(id[:])
	i := Instance{hex.EncodeToString(id[:]), strings.TrimSpace(name), template}
	if owner == "" || !valid(i) {
		return Instance{}, ErrInvalid
	}
	return i, m.save(record{Instance: i, Owner: owner})
}

func (m *Manager) lookup(owner, id string) (record, *slot, error) {
	if m.dir == "" || owner == "" || !validID.MatchString(id) {
		return record{}, nil, ErrUnknown
	}
	var r record
	data, err := os.ReadFile(filepath.Join(m.dir, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return record{}, nil, ErrUnknown
	}
	if err != nil || json.Unmarshal(data, &r) != nil || !valid(r.Instance) || r.ID != id {
		return record{}, nil, ErrStorage
	}
	if r.Owner != owner {
		return record{}, nil, ErrUnknown
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots[id] == nil {
		m.slots[id] = &slot{}
	}
	return r, m.slots[id], nil
}

func (m *Manager) List(ctx context.Context, owner string) ([]Status, error) {
	out := []Status{}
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
		r, s, err := m.lookup(owner, strings.TrimSuffix(e.Name(), ".json"))
		if err == ErrUnknown {
			continue
		}
		if err != nil {
			return nil, err
		}
		item := Status{Instance: r.Instance, State: "stopped"}
		if s.changing.Load() {
			item.State = "busy"
		} else {
			running, err := m.runtime.Running(ctx, r.Instance)
			if err != nil {
				item.State = "error"
				item.Problem = err.Error()
			} else if running {
				item.State = "running"
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func (m *Manager) Start(ctx context.Context, owner, id string) error {
	r, s, err := m.lookup(owner, id)
	if err != nil {
		return err
	}
	if !s.TryLock() {
		return ErrBusy
	}
	defer s.Unlock()
	s.changing.Store(true)
	defer s.changing.Store(false)
	running, err := m.runtime.Running(ctx, r.Instance)
	if err != nil || running {
		return err
	}
	if err = m.runtime.Prepare(ctx, r.Instance, r.Prepared); err != nil {
		return err
	}
	if !r.Prepared {
		r.Prepared = true
		if err = m.save(r); err != nil {
			return err
		}
	}
	return m.runtime.Start(ctx, r.Instance)
}

func (m *Manager) Stop(ctx context.Context, owner, id string) error {
	r, s, err := m.lookup(owner, id)
	if err != nil {
		return err
	}
	if !s.TryLock() {
		return ErrBusy
	}
	defer s.Unlock()
	s.changing.Store(true)
	defer s.changing.Store(false)
	m.mu.Lock()
	view := s.view
	m.mu.Unlock()
	if view != nil {
		view.Close()
	}
	return m.runtime.Stop(ctx, r.Instance)
}

type View struct {
	Pipe
	Context         context.Context
	cancel          context.CancelFunc
	manager         *Manager
	slot            *slot
	owner, login    string
	interrupt, once sync.Once
	work            sync.Mutex
}

func (m *Manager) Open(ctx context.Context, owner, id string) (*View, error) {
	return m.OpenLogin(ctx, owner, id, "")
}

func (m *Manager) OpenLogin(ctx context.Context, owner, id, login string) (*View, error) {
	r, s, err := m.lookup(owner, id)
	if err != nil {
		return nil, err
	}
	if !s.TryLock() {
		return nil, ErrBusy
	}
	defer s.Unlock()
	m.mu.Lock()
	unavailable := m.closed || s.view != nil
	m.mu.Unlock()
	if unavailable {
		return nil, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	pipe, err := m.runtime.Connect(ctx, r.Instance)
	if err != nil {
		cancel()
		return nil, err
	}
	v := &View{Pipe: pipe, Context: ctx, cancel: cancel, slot: s, manager: m, owner: owner, login: login}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		v.Close()
		return nil, ErrStopped
	}
	s.view = v
	m.mu.Unlock()
	context.AfterFunc(ctx, func() { v.Close() })
	return v, nil
}

// Serve owns the reader and writer for the lifetime of the callback. The
// callback joins its workers before returning, including on cancellation.
func (v *View) Serve(fn func()) {
	v.work.Lock()
	defer v.work.Unlock()
	if v.Context.Err() == nil {
		fn()
	}
}

func (v *View) Interrupt() {
	v.interrupt.Do(func() {
		v.cancel()
		v.Pipe.Close()
	})
}

func (v *View) Close() error {
	v.once.Do(func() {
		v.Interrupt()
		v.work.Lock()
		defer v.work.Unlock()
		if p, ok := v.Pipe.(interface{ Wait() error }); ok {
			p.Wait()
		}
		v.manager.mu.Lock()
		if v.slot.view == v {
			v.slot.view = nil
		}
		v.manager.mu.Unlock()
	})
	return nil
}

// Revoke interrupts an owner's current views, optionally confined to one login.
// Shutdown also prevents a pending Connect from admitting a new view.
func (m *Manager) Revoke(owner, login string) { m.drain(owner, login, false) }
func (m *Manager) Shutdown()                  { m.drain("", "", true) }

func (m *Manager) drain(owner, login string, shutdown bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = m.closed || shutdown
	var views []*View
	for _, s := range m.slots {
		if v := s.view; v != nil && (shutdown || v.owner == owner && (login == "" || login == v.login)) {
			views = append(views, v)
		}
	}
	m.mu.Unlock()
	for _, v := range views {
		v.cancel()
	}
	for _, v := range views {
		v.Close()
	}
}
