// Package hostedapp manages local applications and instance-scoped Task grants.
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sync/singleflight"
)

var (
	ErrTimeout   = errors.New("app_timeout")
	ErrWSL       = errors.New("app_wsl")
	ErrIntegrity = errors.New("app_integrity")
	ErrInvalid   = errors.New("app_invalid")
	ErrUnknown   = errors.New("app_not_found")
	ErrStorage   = errors.New("app_storage")
	ErrBusy      = errors.New("app_busy")
	ErrStopped   = errors.New("app_stopped")
	ErrDocker    = errors.New("app_docker")
	ErrArch      = errors.New("app_arch")
	ErrBuild     = errors.New("app_build")
	ErrConflict  = errors.New("app_ownership")
	ErrCleanup   = errors.New("app_cleanup")
	ErrLaunch    = errors.New("app_launch")
	ErrStream    = errors.New("app_stream")

	ErrVolumeInUse = errors.New("app_volume_in_use")
	ErrPurgeFailed = errors.New("app_purge_failed")
)

type Instance struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Template string `json:"template"`
}

type record struct {
	Instance
	Grants   map[string]string `json:"grants,omitempty"`
	Phase    string            `json:"phase,omitempty"`
	Target   Endpoint          `json:"target,omitempty"`
	Owner    string            `json:"owner"`
	Prepared bool              `json:"prepared"`
	// Only a newly created record proves no engine operation has been
	// attempted. Legacy records and a failed start can also lack a volume.
	Unstarted bool `json:"unstarted,omitempty"`
}

type Status struct {
	Instance
	Location    string `json:"location,omitempty"`
	SharedCount int    `json:"shared_count,omitempty"`
	State       string `json:"state"`
	Problem     string `json:"problem,omitempty"`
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
	revision atomic.Uint64 // odd during start/stop, even otherwise
	readers  atomic.Int32
	// admission protects the two channels and the nonblocking lock attempt.
	// Never hold it over I/O, a blocking instance lock, or a channel wait.
	admission sync.Mutex
	taskDone  chan struct{}
	ownerWait chan struct{} // reserved for an owner joining this exact Task call

	opens    []TaskOpen      // guarded by the instance lock
	opening  *taskOpening    // protected by Manager.mu, before the first frame
	revoking map[string]bool // protected by Manager.mu
	views    map[*View]bool  // protected by Manager.mu, independently of lifecycle locking
}

type Manager struct {
	dir          string
	runtime      Runtime
	mu           sync.Mutex
	files        sync.RWMutex
	slots        map[string]*slot
	targets      map[string]Endpoint
	closed       bool
	probes       singleflight.Group
	probeSlots   chan struct{}
	probeCtx     context.Context
	cancelProbes context.CancelFunc
	lastWSLProbe time.Time // last successful status check, protected by mu
}

func New(dataDir string, driver Runtime) *Manager {
	if driver == nil {
		driver = Docker{}
	}
	if dataDir != "" {
		dataDir = filepath.Join(dataDir, "hosted-apps")
	}
	limit := 4
	if driver.Location() == "wsl" {
		limit = 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{dir: dataDir, runtime: driver, slots: make(map[string]*slot), probeSlots: make(chan struct{}, limit), probeCtx: ctx, cancelProbes: cancel}
}

func (m *Manager) Location() string { return m.runtime.Location() }

var validID = regexp.MustCompile("^[0-9a-f]{32}$")

func valid(i Instance) bool {
	return validID.MatchString(i.ID) && (i.Template == "editor" || i.Template == "wechat") &&
		i.Name != "" && utf8.RuneCountInString(i.Name) <= 64 && strings.IndexFunc(i.Name, unicode.IsControl) < 0
}

func (m *Manager) save(r record) error {
	// On Windows a concurrent ReadFile may deny delete sharing during Rename.
	m.files.Lock()
	defer m.files.Unlock()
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
	return m.CreateIn(context.Background(), owner, name, template, "")
}
func (m *Manager) CreateIn(ctx context.Context, owner, name, template, selection string) (Instance, error) {
	var id [16]byte
	rand.Read(id[:])
	i := Instance{hex.EncodeToString(id[:]), strings.TrimSpace(name), template}
	if owner == "" || !valid(i) {
		return Instance{}, ErrInvalid
	}
	r := record{Instance: i, Owner: owner, Unstarted: m.Location() == "wsl"}
	if _, ok := m.runtime.(Docker); ok {
		target, err := m.selectTarget(ctx, selection, template)
		if err != nil {
			return Instance{}, err
		}
		r.Target = target
		r.Unstarted = true
	}
	return i, m.save(r)
}

func (m *Manager) lookup(owner, id string) (record, *slot, error) {
	if m.dir == "" || owner == "" || !validID.MatchString(id) {
		return record{}, nil, ErrUnknown
	}
	var r record
	m.files.RLock()
	data, err := os.ReadFile(filepath.Join(m.dir, id+".json"))
	m.files.RUnlock()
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

// Share only concurrent reads, never cached results. Each WSL status check
// starts several processes. Tabs must share the same budget, and cancellation
// of one HTTP request must not invalidate another tab's result.
func (m *Manager) statusProbe(r record, s *slot, revision uint64, retry bool) <-chan singleflight.Result {
	key := r.ID + ":" + strconv.FormatUint(revision, 10)
	return m.probes.DoChan(key, func() (any, error) {
		total := 15 * time.Second
		if retry {
			total = 10 * time.Second
		}
		queued, done := context.WithTimeout(m.probeCtx, total)
		defer done()
		select {
		case m.probeSlots <- struct{}{}:
			defer func() { <-m.probeSlots }()
		case <-queued.Done():
			return false, ErrTimeout
		}
		// Queueing, the first read and any recovery share the same deadline
		// and slot. Never replay a write or start a separate WSL probe.
		wsl := m.Location() == "wsl"
		m.mu.Lock()
		cold := wsl && time.Since(m.lastWSLProbe) >= 8*time.Second
		m.mu.Unlock()
		check := func(limit time.Duration) (bool, error) {
			if queued.Err() != nil || s.revision.Load() != revision || s.readers.Load() == 0 {
				return false, ErrTimeout
			}
			ctx, cancel := context.WithTimeout(queued, limit)
			defer cancel()
			driver, err := m.resolve(ctx, r)
			if err != nil {
				return false, err
			}
			running, err := driver.Running(ctx, r.Instance)
			if ctx.Err() != nil {
				return false, ErrTimeout
			}
			return running, err
		}
		budget := 5 * time.Second
		if cold {
			budget = 10 * time.Second
		}
		running, err := check(budget)
		if cold && !retry && err == ErrTimeout {
			// docker.short can expire while WSL is still starting. Leave
			// some headroom for the HTTP handler to return per-app results.
			running, err = check(4 * time.Second)
		}
		if wsl && err == nil {
			m.mu.Lock()
			m.lastWSLProbe = time.Now()
			m.mu.Unlock()
		}
		return running, err
	})
}

func (m *Manager) List(ctx context.Context, owner string) ([]Status, error) {
	return m.ListForPage(ctx, owner, false, nil)
}

// ListForPage lets the Web client render WSL rows before touching Docker.
// A delayed retry is a single read of the affected instances only. It shares
// any in-flight check for the same revision, including checks by other tabs.
func (m *Manager) ListForPage(ctx context.Context, owner string, summary bool, retryIDs []string) ([]Status, error) {
	var retry map[string]bool
	if len(retryIDs) != 0 {
		if summary {
			return nil, ErrInvalid
		}
		retry = make(map[string]bool, len(retryIDs))
		for _, id := range retryIDs {
			if !validID.MatchString(id) {
				return nil, ErrInvalid
			}
			retry[id] = true
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	out := []Status{}
	entries, err := os.ReadDir(m.dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, ErrStorage
	}
	var partial error
	var probes sync.WaitGroup
	runningDistros := sync.OnceValues(func() (map[string]bool, error) { return runningWSL(ctx) })
	type snapshot struct {
		slot     *slot
		revision uint64
	}
	var snapshots []snapshot
	slots := make(chan struct{}, 4)
	out = make([]Status, 0, len(entries))
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if retry != nil && !retry[id] {
			continue
		}
		r, s, err := m.lookup(owner, id)
		if err == ErrUnknown {
			continue
		}
		if err != nil {
			// A damaged record cannot establish ownership. Do not reveal the
			// file name or contents, and keep the other instances usable.
			partial = ErrStorage
			continue
		}
		out = append(out, Status{Instance: r.Instance, SharedCount: len(r.Grants), Location: r.Target.name(), State: "stopped"})
		item := &out[len(out)-1]
		revision := s.revision.Load()
		snapshots = append(snapshots, snapshot{s, revision})
		if revision%2 != 0 {
			item.State = "busy"
			continue
		}
		if r.Phase != "" {
			item.State = r.Phase
			continue
		}
		if _, ok := m.runtime.(Docker); ok && r.Target.Engine == "" {
			item.State, item.Problem = "error", ErrLegacy.Error()
			continue
		}
		if r.Unstarted && !r.Prepared {
			continue
		}
		if summary && m.Location() == "wsl" {
			item.State = "checking"
			continue
		}
		slots <- struct{}{}
		probes.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() != nil {
				item.State, item.Problem = "error", ErrTimeout.Error()
				return
			}
			if item.skipSleeping(r.Target, runningDistros) {
				return
			}
			s.readers.Add(1)
			defer s.readers.Add(-1)
			select {
			case result := <-m.statusProbe(r, s, revision, retry != nil):
				if result.Err != nil {
					item.State, item.Problem = "error", result.Err.Error()
				} else if result.Val == true {
					item.State = "running"
				}
			case <-ctx.Done():
				item.State, item.Problem = "error", ErrTimeout.Error()
			}
		})
	}
	probes.Wait()
	// A slow sibling can keep a completed result in the list across a
	// start or stop. Discard it and let the existing busy refresh re-read.
	for j, snap := range snapshots {
		if snap.slot.revision.Load() != snap.revision {
			out[j].State, out[j].Problem = "busy", ""
		}
	}
	return out, partial
}

type lockKind uint8

const (
	lifecycleChange lockKind = iota // Stop, Manage and Bind never wait
	ownerStart
	ownerConnect
	taskOperation
)

// Publish a Task's completion signal atomically with acquisition. While an
// owner waits, another Task operation must fail fast instead of overtaking
// it. A lifecycle change may still win and invalidates that particular wait.
func (s *slot) acquire(ctx context.Context, kind lockKind) error {
	s.admission.Lock()
	if kind != lifecycleChange && s.ownerWait != nil {
		s.admission.Unlock()
		return ErrBusy
	}
	if s.TryLock() {
		if kind == taskOperation {
			s.taskDone = make(chan struct{})
		}
		s.ownerWait = nil
		s.admission.Unlock()
		return nil
	}
	done := s.taskDone
	if done == nil || (kind != ownerStart && kind != ownerConnect) {
		s.admission.Unlock()
		return ErrBusy
	}
	s.ownerWait = done
	s.admission.Unlock()

	select {
	case <-ctx.Done():
	case <-done:
	}

	s.admission.Lock()
	defer s.admission.Unlock()
	if s.ownerWait != done {
		return ErrBusy
	}
	s.ownerWait = nil
	if ctx.Err() != nil {
		return ErrTimeout
	}
	if !s.TryLock() {
		return ErrBusy
	}
	return nil
}

// Lock before consuming the fresh-record marker. Never write an older
// unprepared snapshot over a volume prepared by an overlapping start.
func (m *Manager) lockRecord(ctx context.Context, owner, id string, kind lockKind) (record, *slot, error) {
	r, s, err := m.lookup(owner, id)
	if err != nil {
		return record{}, nil, err
	}
	if err := s.acquire(ctx, kind); err != nil {
		return record{}, nil, err
	}
	r, _, err = m.lookup(owner, id)
	if err != nil {
		s.unlockInstance()
		return record{}, nil, err
	}
	if kind == lifecycleChange || kind == ownerStart || r.Unstarted {
		s.revision.Add(1)
	}
	return r, s, nil
}

func (m *Manager) lockInstance(ctx context.Context, owner, id string, kind lockKind) (record, *slot, error) {
	r, s, err := m.lockRecord(ctx, owner, id, kind)
	if err != nil {
		return record{}, nil, err
	}
	if _, ok := m.runtime.(Docker); ok && r.Target.Engine == "" {
		err = ErrLegacy
	}
	if r.Phase != "" {
		err = ErrUnknown
	}
	if err == nil && kind != ownerConnect && r.Unstarted {
		r.Unstarted = false
		err = m.save(r)
	}
	if err != nil {
		s.unlockInstance()
		return record{}, nil, err
	}
	return r, s, nil
}

func (s *slot) unlockInstance() {
	if s.revision.Load()%2 != 0 {
		s.revision.Add(1)
	}
	s.admission.Lock()
	if s.taskDone != nil {
		close(s.taskDone)
		s.taskDone = nil
	}
	s.Unlock()
	s.admission.Unlock()
}

func (m *Manager) Start(ctx context.Context, owner, id string) error {
	r, s, err := m.lockInstance(ctx, owner, id, ownerStart)
	if err != nil {
		return err
	}
	defer s.unlockInstance()
	_, err = m.ensureRunning(ctx, r, func() bool { return ctx.Err() == nil })
	return err
}

// Called under the instance lock. A Task must still be authorized after each
// potentially slow preflight and before crossing a lifecycle boundary.
func (m *Manager) ensureRunning(ctx context.Context, r record, allowed func() bool) (Runtime, error) {
	if !allowed() {
		return nil, ErrUnknown
	}
	// Bound the entire cold preflight, including any short read retry.
	// Never pass this deadline to Prepare, Start or the connected session.
	probe := ctx
	cold := m.Location() == "wsl" && r.Target.sleepingWSL(func() (map[string]bool, error) { return runningWSL(ctx) })
	if cold {
		var cancel context.CancelFunc
		probe, cancel = context.WithTimeout(ctx, coldWSLTimeout)
		defer cancel()
	}
	var driver Runtime
	var err error
	check := func(ctx context.Context, waking bool) (bool, error) {
		if ctx.Err() != nil {
			return false, ErrTimeout
		}
		if !allowed() {
			return false, ErrUnknown
		}
		driver, err = m.resolveEngine(ctx, r, waking)
		if err != nil {
			return false, err
		}
		return driver.Running(ctx, r.Instance)
	}
	running, err := check(probe, cold)
	if err == ErrTimeout && probe.Err() == nil && m.Location() == "wsl" {
		retry, cancel := context.WithTimeout(probe, 10*time.Second)
		running, err = check(retry, false)
		if retry.Err() != nil {
			err = ErrTimeout
		}
		cancel()
	}
	if probe.Err() == context.DeadlineExceeded {
		return nil, ErrTimeout
	}
	if !allowed() {
		return nil, ErrUnknown
	}
	if err != nil || running {
		return driver, err
	}
	return driver, m.prepareChecked(ctx, driver, r, allowed)
}
func (m *Manager) prepareStart(ctx context.Context, driver Runtime, r record) error {
	return m.prepareChecked(ctx, driver, r, func() bool { return ctx.Err() == nil })
}

func (m *Manager) prepareChecked(ctx context.Context, driver Runtime, r record, allowed func() bool) error {
	if err := driver.Prepare(ctx, r.Instance, r.Prepared); err != nil {
		return err
	}
	if !r.Prepared {
		r.Prepared = true
		if err := m.save(r); err != nil {
			return err
		}
	}
	if !allowed() {
		return ErrUnknown
	}
	return driver.Start(ctx, r.Instance)
}

func (m *Manager) Stop(ctx context.Context, owner, id string) error {
	r, s, err := m.lockInstance(ctx, owner, id, lifecycleChange)
	if err != nil {
		return err
	}
	defer s.unlockInstance()
	m.closeViews(s)
	driver, err := m.resolve(ctx, r)
	if err != nil {
		return err
	}
	return driver.Stop(ctx, r.Instance)
}

type View struct {
	Pipe
	Context             context.Context
	cancel              context.CancelFunc
	manager             *Manager
	slot                *slot
	owner, login        string
	task, turn, session string
	pendingGrant        string // guarded by Manager.mu until the first owner frame
	next                int64
	interrupt, once     sync.Once
	work                sync.Mutex
}

func (m *Manager) Open(ctx context.Context, owner, id string) (*View, error) {
	return m.OpenLogin(ctx, owner, id, "")
}

// A status check or reconnect must not wake a sleeping distribution.
// Only an explicit start/open is allowed to resolve Docker there.
func passiveCheck(ctx context.Context, r record) error {
	if r.Unstarted && !r.Prepared {
		return ErrStopped
	}
	if r.Target.Kind == "wsl" {
		names, err := runningWSL(ctx)
		if err != nil {
			return err
		}
		if !names[strings.ToLower(r.Target.Distribution)] {
			return ErrStopped
		}
	}
	return nil
}

func (m *Manager) OpenLogin(ctx context.Context, owner, id, login string) (*View, error) {
	return m.OpenViewer(ctx, owner, id, login, nil)
}

// An automatic join must still refer to the same live share. Check before
// consulting the engine, under the lock shared with stop, revoke and rebuild.
func (m *Manager) OpenViewer(ctx context.Context, owner, id, login string, follow *TaskOpen) (*View, error) {
	r, s, err := m.lockInstance(ctx, owner, id, ownerConnect)
	if err != nil {
		return nil, err
	}
	defer s.unlockInstance()
	var grant string
	if follow != nil {
		grant = r.Grants[follow.TaskID]
		m.mu.Lock()
		revoking := s.revoking[grant]
		m.mu.Unlock()
		if grant == "" || revoking || !follow.Fresh() || !slices.Contains(s.opens, *follow) {
			return nil, ErrUnknown
		}
	}
	if err := passiveCheck(ctx, r); err != nil {
		return nil, err
	}
	m.mu.Lock()
	unavailable := m.closed || len(s.views) >= 16
	m.mu.Unlock()
	if unavailable {
		return nil, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	driver, err := m.resolve(ctx, r)
	if err != nil {
		cancel()
		return nil, err
	}
	pipe, err := driver.Connect(ctx, r.Instance)
	if err != nil {
		cancel()
		return nil, err
	}
	v := &View{Pipe: pipe, Context: ctx, cancel: cancel, slot: s, manager: m, owner: owner, login: login, pendingGrant: grant}
	if !m.admit(v) {
		v.Close()
		return nil, ErrBusy
	}
	return v, nil
}
func (m *Manager) admit(v *View) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || v.slot.revoking[v.pendingGrant] || len(v.slot.views) >= 16 {
		return false
	}
	if v.slot.views == nil {
		v.slot.views = make(map[*View]bool)
	}
	v.slot.views[v] = true
	context.AfterFunc(v.Context, func() { v.Close() })
	return true
}

// FirstOwnerFrame commits an automatic join. Revocation cancels pending
// joins, but an established owner stream no longer depends on the grant.
func (v *View) FirstOwnerFrame() bool {
	v.manager.mu.Lock()
	defer v.manager.mu.Unlock()
	if v.Context.Err() != nil || v.slot.revoking[v.pendingGrant] {
		return false
	}
	v.pendingGrant = ""
	return true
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
		delete(v.slot.views, v)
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
	if shutdown {
		m.cancelProbes()
	}
	var views []*View
	for _, s := range m.slots {
		for v := range s.views {
			if shutdown || v.owner == owner && (login == "" || login == v.login) {
				views = append(views, v)
			}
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
