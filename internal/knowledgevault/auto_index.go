package knowledgevault

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// AutoIndexInterval is how often the vault is polled for external edits. A
// poll is used instead of a platform watcher so Windows, Linux and WSL behave
// the same and no extra native dependency ships with the control plane.
const AutoIndexInterval = 3 * time.Second

type autoIndexStamp struct {
	modified int64
	size     int64
	dir      bool
}

// autoIndexSnapshot records metadata for Markdown and the directories that
// may need navigation backfill. A poll reads file bytes only to check whether
// a changed path still contains a known, already-projected local write.
func autoIndexSnapshot(vaultPath string) (map[string]autoIndexStamp, error) {
	snapshot := map[string]autoIndexStamp{}
	err := filepath.WalkDir(vaultPath, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		relative, err := filepath.Rel(vaultPath, filePath)
		if err != nil || relative == "." {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			name := strings.ToLower(entry.Name())
			if strings.HasPrefix(name, ".") || skippedDirectoryNames[name] {
				return filepath.SkipDir
			}
			if name != "inbox" { // Inbox never needs a backfilled page.
				snapshot[relative] = autoIndexStamp{dir: true}
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			return nil
		}
		if relative == readmeFileName {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		snapshot[relative] = autoIndexStamp{modified: info.ModTime().UnixNano(), size: info.Size()}
		return nil
	})
	return snapshot, err
}

// Caller holds m.mu so the comparison sees a consistent local write boundary.
func (m *Manager) autoIndexExternalChange(before, after map[string]autoIndexStamp) bool {
	for relative, previous := range before {
		if _, exists := after[relative]; !exists {
			if expected, local := m.autoIndexedPaths[relative]; !local || expected != "" {
				return true
			}
		} else if previous != after[relative] && !m.matchesIndexedPath(relative, after[relative]) {
			return true
		}
	}
	for relative, current := range after {
		if _, exists := before[relative]; !exists && !m.matchesIndexedPath(relative, current) {
			return true
		}
	}
	return false
}

func (m *Manager) matchesIndexedPath(relative string, stamp autoIndexStamp) bool {
	expected, local := m.autoIndexedPaths[relative]
	if !local {
		return false
	}
	if stamp.dir {
		return expected == "directory"
	}
	root, err := os.OpenRoot(m.config.VaultPath)
	if err != nil {
		return false
	}
	defer root.Close()
	raw, _, err := (&documentChanges{root: root}).read(relative)
	return err == nil && expected == hashBytes(raw)
}

// StartAutoIndex begins the single-writer auto-index loop. It is idempotent
// and stops on Close or when ctx is cancelled. The first tick establishes a
// baseline; only later changes trigger a rebuild. The startup reconciliation
// performs the initial repair.
func (m *Manager) StartAutoIndex(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = AutoIndexInterval
	}
	m.autoLifecycleMu.Lock()
	defer m.autoLifecycleMu.Unlock()
	if m.autoCancel != nil {
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.autoCancel = cancel
	m.autoDone = done
	// Establish the baseline before returning so a caller that edits the vault
	// immediately after StartAutoIndex still produces a change tick.
	m.mu.Lock()
	m.autoIndexedPaths = map[string]string{}
	m.mu.Unlock()
	// Serialize the baseline with local writes, but let other readers in.
	m.mu.RLock()
	baseline, _ := autoIndexSnapshot(m.config.VaultPath)
	m.mu.RUnlock()
	go func() {
		defer close(done)
		var rebuilds sync.WaitGroup
		defer rebuilds.Wait()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
			}
			m.mu.RLock()
			generation := m.autoIndexGeneration
			m.mu.RUnlock()
			if runCtx.Err() != nil {
				return
			}
			snapshot, err := autoIndexSnapshot(m.config.VaultPath)
			if runCtx.Err() != nil {
				return
			}
			if err != nil {
				m.recordAutoIndexError(fmt.Errorf("scan vault: %w", err))
				continue
			}
			if accepted, external := m.compareAutoIndex(generation, baseline, snapshot); accepted {
				baseline = snapshot
				if external {
					m.enqueueAutoIndex(runCtx, &rebuilds)
				}
			}
		}
	}()
}

// AutoCommit holds a read lock while staging. Even a pending writer
// would block subsequent WithReader calls behind Git. An idle poll has
// nothing to publish under the write lock.
func (m *Manager) compareAutoIndex(generation uint64, before, after map[string]autoIndexStamp) (accepted, external bool) {
	m.mu.RLock()
	if generation != m.autoIndexGeneration {
		// The scan crossed a local write. Keep the old baseline.
		m.mu.RUnlock()
		return false, false
	}
	external = m.autoIndexExternalChange(before, after)
	clearLocal := len(m.autoIndexedPaths) != 0
	m.mu.RUnlock()
	if clearLocal {
		m.mu.Lock()
		// Never discard writes that arrived after the comparison.
		if generation == m.autoIndexGeneration {
			clear(m.autoIndexedPaths)
		}
		m.mu.Unlock()
	}
	return true, external
}

// autoIndexState is guarded by autoMu; it is separate from m.mu so Status can
// read health without waiting for a long rebuild.
type autoIndexState struct {
	lastAt     time.Time
	lastError  string
	failures   int
	running    bool
	pending    int
	lastReport RebuildReport
}

func (m *Manager) recordAutoIndexError(err error) {
	m.autoMu.Lock()
	m.auto.failures++
	m.auto.lastError = err.Error()
	m.autoMu.Unlock()
	log.Printf("automatic knowledge index update failed: %v", err)
}

// enqueueAutoIndex coalesces bursts into at most one queued rebuild. A running
// rebuild records one pending tick; the loop immediately picks it up after.
func (m *Manager) enqueueAutoIndex(ctx context.Context, rebuilds *sync.WaitGroup) {
	m.autoMu.Lock()
	defer m.autoMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if m.auto.running {
		m.auto.pending = 1
		return
	}
	m.auto.running = true
	rebuilds.Go(func() { m.runAutoIndexLoop(ctx) })
}

func (m *Manager) runAutoIndexLoop(ctx context.Context) {
	for {
		var report RebuildReport
		var err error
		m.mu.Lock()
		started := ctx.Err() == nil
		if started {
			// Finish an admitted rebuild so cancellation cannot interrupt the
			// projection after the directory pages have been written.
			report, err = m.rebuildLocked(context.WithoutCancel(ctx))
		}
		m.mu.Unlock()

		m.autoMu.Lock()
		if started {
			m.auto.lastAt = time.Now().UTC()
			if err != nil {
				m.auto.failures++
				m.auto.lastError = err.Error()
			} else {
				m.auto.failures = 0
				m.auto.lastError = ""
				m.auto.lastReport = report
			}
		}
		pending := m.auto.pending
		m.auto.pending = 0
		if ctx.Err() != nil || pending == 0 {
			m.auto.running = false
			m.autoMu.Unlock()
			return
		}
		m.autoMu.Unlock()
	}
}

// AutoIndexHealth is exposed in the read-only settings panel. It never offers
// a manual rebuild; a failing loop is reported as "needs attention".
type AutoIndexHealth struct {
	LastAt    time.Time `json:"last_at,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	Failures  int       `json:"failures"`
	Running   bool      `json:"running"`
	Pending   int       `json:"pending"`
	Entries   int       `json:"entries,omitempty"`
}

// AutoIndexHealth returns a snapshot safe to render while a rebuild is running.
func (m *Manager) AutoIndexHealth() AutoIndexHealth {
	m.autoMu.Lock()
	defer m.autoMu.Unlock()
	return AutoIndexHealth{
		LastAt: m.auto.lastAt, LastError: m.auto.lastError, Failures: m.auto.failures,
		Running: m.auto.running, Pending: m.auto.pending, Entries: m.auto.lastReport.Entries,
	}
}

// The caller holds autoLifecycleMu and leaves mu free for the worker to exit.
func (m *Manager) stopAutoIndex() {
	if m.autoCancel == nil {
		return
	}
	m.autoCancel()
	<-m.autoDone
	m.autoCancel, m.autoDone = nil, nil
}

// RecoverIndex repairs a missing or corrupt index from the files. A corrupt
// index file is moved aside (never deleted in place) and rebuilt; if even that
// fails, the error is returned and the caller keeps the previous state.
func (m *Manager) RecoverIndex(ctx context.Context) (RebuildReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !VaultInitialized(m.config.VaultPath) {
		return RebuildReport{}, ErrVaultNotInitialized
	}
	report, err := m.rebuildLocked(ctx)
	if err == nil {
		return report, nil
	}
	if _, statErr := os.Stat(m.config.IndexPath); statErr != nil {
		return report, err
	}
	quarantine := m.config.IndexPath + ".corrupt-" + time.Now().UTC().Format("20060102T150405")
	if renameErr := os.Rename(m.config.IndexPath, quarantine); renameErr != nil {
		return report, fmt.Errorf("%w (quarantine index: %v)", err, renameErr)
	}
	log.Printf("quarantined corrupt knowledge index at %s", quarantine)
	report, retryErr := m.rebuildLocked(ctx)
	if retryErr != nil {
		return report, fmt.Errorf("rebuild after quarantining the index: %w", retryErr)
	}
	return report, nil
}
