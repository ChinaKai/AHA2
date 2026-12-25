package selfupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	cacheTTL       = 5 * time.Minute
	installTimeout = 20 * time.Minute

	Idle        = "idle"
	Checking    = "checking"
	Downloading = "downloading"
	Verifying   = "verifying"
	Installing  = "installing"
	Restarting  = "restarting"
	Succeeded   = "succeeded"
	Failed      = "failed"
)

var (
	ErrBusy   = errors.New("已有升级正在进行")
	ErrTarget = errors.New("目标版本与 GitHub 最新版本不符，或没有可升级的新版本")
)

type ActiveTasksError struct{ Count int }

func (e *ActiveTasksError) Error() string { return "请确认中断正在运行的任务后再升级" }

type UnavailableError struct{ Reason string }

func (e *UnavailableError) Error() string { return e.Reason }

type Config struct {
	Version     string
	DataDir     string
	Listen      string
	Client      ClientFactory
	ActiveTasks func(context.Context) (int, error)
	Logger      *slog.Logger
}

type Status struct {
	State           string     `json:"state"`
	TargetVersion   string     `json:"target_version,omitempty"`
	FromVersion     string     `json:"from_version,omitempty"`
	DownloadedBytes int64      `json:"downloaded_bytes"`
	TotalBytes      int64      `json:"total_bytes"`
	Message         string     `json:"message,omitempty"`
	Error           string     `json:"error,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty"`
	LogPath         string     `json:"log_path,omitempty"`
}

type View struct {
	CurrentVersion  string     `json:"current_version"`
	Platform        string     `json:"platform"`
	CanUpgrade      bool       `json:"can_upgrade"`
	Reason          string     `json:"reason,omitempty"`
	ReasonCode      string     `json:"reason_code,omitempty"`
	LatestVersion   string     `json:"latest_version,omitempty"`
	ReleaseURL      string     `json:"release_url,omitempty"`
	PublishedAt     *time.Time `json:"published_at,omitempty"`
	CheckedAt       *time.Time `json:"checked_at,omitempty"`
	HasUpdate       bool       `json:"has_update"`
	ActiveTaskCount int        `json:"active_task_count"`
	Status          Status     `json:"status"`
}

type Service struct {
	config        Config
	source        github
	root          string
	assetName     string
	platform      string
	installer     installer
	runtimeReason string

	mu             sync.Mutex
	status         Status
	jobID          string
	persisted      []byte
	statusErr      error
	restorePending bool
	pendingFailure *failedUpdate
	workerActive   bool
	release        release
	checkedAt      time.Time
	// Concurrent checks share the in-flight request. It is created only by
	// owner requests and never by a timer.
	check *releaseCheck

	changesMu        sync.Mutex
	changes          Changes
	changesCheckedAt time.Time
}

type releaseCheck struct {
	done chan struct{}
	err  error
}

// New returns a usable service alongside a startup I/O error so subsequent
// Snapshot or Apply calls can recover. Invalid data cannot be mounted.
func New(config Config) (*Service, error) {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	var install installer
	var reason string
	name := platformAsset(runtime.GOOS, runtime.GOARCH)
	if name != "" && versionParts(config.Version) != nil {
		install, reason = detectInstaller(config.DataDir, config.Listen)
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	s := &Service{
		config: config, platform: platform, assetName: name, installer: install, runtimeReason: reason,
		root: filepath.Join(config.DataDir, "self-update"), status: Status{State: Idle},
		source: github{api: "https://api.github.com", web: "https://github.com", client: config.Client},
	}
	s.restorePending = true
	s.reconcileLocked()
	if errors.Is(s.statusErr, errInvalidStatus) {
		return nil, s.statusErr
	}
	return s, s.statusErr
}

func (s *Service) count(ctx context.Context) (int, error) {
	if s.config.ActiveTasks != nil {
		return s.config.ActiveTasks(ctx)
	}
	return 0, nil
}

func (s *Service) Snapshot(ctx context.Context) (View, error) {
	count, err := s.count(ctx)
	if err != nil {
		return View{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconcileLocked()
	if s.statusErr != nil {
		return View{}, s.statusErr
	}
	return s.viewLocked(count), nil
}

func (s *Service) Check(ctx context.Context, force bool) (View, error) {
	if err := s.checkRelease(ctx, force); err != nil {
		return View{}, err
	}
	return s.Snapshot(ctx)
}

func (s *Service) checkRelease(ctx context.Context, force bool) error {
	s.mu.Lock()
	if inFlight := s.check; inFlight != nil {
		s.mu.Unlock()
		select {
		case <-inFlight.done:
			return inFlight.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !force && time.Since(s.checkedAt) < cacheTTL {
		s.mu.Unlock()
		return nil
	}
	inFlight := &releaseCheck{done: make(chan struct{})}
	s.check = inFlight
	s.mu.Unlock()
	// One disconnected browser should not cancel a check shared by other owners.
	result, err := s.source.discover(context.WithoutCancel(ctx))
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.release, s.checkedAt = result, time.Now().UTC()
	}
	inFlight.err = err
	s.check = nil
	close(inFlight.done)
	return err
}

func (s *Service) viewLocked(count int) View {
	view := View{
		CurrentVersion: s.config.Version, Platform: s.platform, Status: s.status,
		ActiveTaskCount: count, LatestVersion: s.release.Tag, ReleaseURL: s.release.URL,
		PublishedAt: s.release.PublishedAt,
	}
	if s.check != nil && view.Status.State == Idle {
		view.Status.State = Checking
	}
	if !s.checkedAt.IsZero() {
		checkedAt := s.checkedAt
		view.CheckedAt = &checkedAt
	}
	if order, ok := compareVersions(s.release.Tag, s.config.Version); ok {
		view.HasUpdate = order > 0
	}
	view.ReasonCode, view.Reason = s.unavailableLocked()
	view.CanUpgrade = view.Reason == ""
	return view
}

func (s *Service) unavailableLocked() (string, string) {
	switch {
	case versionParts(s.config.Version) == nil:
		return "development", "当前版本为开发或非标准构建，无法一键升级。"
	case s.assetName == "":
		return "platform", "当前系统或架构没有一键升级安装包。"
	case s.runtimeReason != "":
		return "installation", s.runtimeReason
	case s.release.Tag != "" && (s.release.asset(s.assetName).URL == "" || s.release.asset(checksumName).URL == ""):
		return "missing_assets", "此 Release 缺少当前平台安装包或 SHA256SUMS，请前往 Release 页面。"
	case s.release.asset(s.assetName).Size > maxPackage:
		return "oversize", "当前平台安装包超过 512 MiB，无法一键升级。"
	}
	return "", ""
}

func (s *Service) Apply(ctx context.Context, target string, confirm bool) (View, error) {
	if !validTag(target) {
		return View{}, ErrTarget
	}
	s.mu.Lock()
	s.reconcileLocked()
	statusErr := s.statusErr
	busy := s.workerActive || running(s.status.State)
	s.mu.Unlock()
	if statusErr != nil {
		return View{}, statusErr
	}
	if busy {
		return View{}, ErrBusy
	}
	// Check the interrupt guard before any potentially slow GitHub request.
	if err := s.checkActiveTasks(ctx, confirm); err != nil {
		return View{}, err
	}
	if err := s.checkRelease(ctx, false); err != nil {
		return View{}, &UnavailableError{Reason: err.Error()}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.statusErr != nil {
		return View{}, s.statusErr
	}
	if s.workerActive || running(s.status.State) {
		return View{}, ErrBusy
	}
	count, err := s.count(ctx)
	if err != nil {
		return View{}, err
	}
	if count > 0 && !confirm {
		return View{}, &ActiveTasksError{Count: count}
	}
	view := s.viewLocked(count)
	if !view.CanUpgrade {
		return View{}, &UnavailableError{Reason: view.Reason}
	}
	if target != s.release.Tag || !view.HasUpdate {
		return View{}, ErrTarget
	}
	id, err := newJobID()
	if err != nil {
		return View{}, err
	}
	logPath := filepath.Join(s.root, "logs", id+".log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		return View{}, err
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return View{}, err
	}
	log.Close()
	now := time.Now().UTC()
	next := Status{
		State: Downloading, TargetVersion: target, FromVersion: s.config.Version,
		Message: "正在下载并校验官方安装包", StartedAt: &now, UpdatedAt: &now, LogPath: logPath,
	}
	if err := s.persist(next, id); err != nil {
		os.Remove(logPath)
		return View{}, err
	}
	s.jobID, s.status, s.workerActive = id, next, true
	go s.runUpgrade(s.release, s.release.asset(s.assetName), id, logPath, confirm)
	return s.viewLocked(count), nil
}

func (s *Service) checkActiveTasks(ctx context.Context, confirm bool) error {
	if confirm {
		return nil
	}
	count, err := s.count(ctx)
	if err == nil && count > 0 {
		return &ActiveTasksError{Count: count}
	}
	return err
}

func running(state string) bool {
	switch state {
	case Downloading, Verifying, Installing, Restarting:
		return true
	}
	return false
}

func newJobID() (string, error) {
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func (s *Service) jobDir(tag, id string) string {
	return filepath.Join(s.root, "downloads", tag, id)
}

func (s *Service) cleanJob(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		s.config.Logger.Warn("clean self-update download", "error", err)
	}
	// Other jobs, if any, keep their own directory.
	_ = os.Remove(filepath.Dir(dir))
}

func (s *Service) runUpgrade(rel release, a asset, id, logPath string, confirm bool) {
	dir := s.jobDir(rel.Tag, id)
	err := s.prepareUpgrade(rel, a, id, dir, logPath, confirm)
	if err != nil {
		s.cleanJob(dir)
		appendLog(logPath, err.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobID != id {
		return
	}
	s.workerActive = false
	if err != nil && s.pendingFailure == nil && running(s.status.State) && !errors.Is(s.statusErr, errStatusChanged) {
		s.commitFailureLocked(failedUpdate{detail: err.Error()})
	}
}

func (s *Service) prepareUpgrade(rel release, a asset, id, dir, logPath string, confirm bool) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()
	var lastWrite time.Time
	var progressErr error
	filename, err := s.source.download(ctx, rel, a, dir, func(n, total int64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if progressErr != nil || s.jobID != id || s.status.State != Downloading {
			return
		}
		next := s.status
		next.DownloadedBytes, next.TotalBytes = n, total
		if time.Since(lastWrite) < time.Second {
			s.status = next
			return
		}
		lastWrite = time.Now()
		if err := s.commitLocked(next); err != nil {
			// A blocked progress sample is logged by persist. The mandatory
			// Verifying and Installing transitions still have to commit.
			if transientStatusError(err, runtime.GOOS == "windows") {
				return
			}
			progressErr = err
			cancel()
		}
	}, func() error {
		if progressErr != nil {
			return progressErr
		}
		return s.advance(id, Downloading, Verifying, "正在校验 SHA-256")
	})
	if progressErr != nil {
		return progressErr
	}
	if err != nil {
		return err
	}
	if strings.HasSuffix(a.Name, ".tar.gz") {
		filename, err = extractPackage(filename, dir, strings.TrimSuffix(a.Name, ".tar.gz"))
		if err != nil {
			return fmt.Errorf("解压平台安装包：%w", err)
		}
	}
	guardCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := s.checkActiveTasks(guardCtx, confirm); err != nil {
		var active *ActiveTasksError
		if errors.As(err, &active) {
			return fmt.Errorf("下载期间有 %d 个任务开始运行，请确认后重试升级", active.Count)
		}
		return fmt.Errorf("安装前检查运行中的任务：%w", err)
	}
	if err := s.advance(id, Verifying, Installing, "正在启动独立安装器"); err != nil {
		return err
	}
	return s.installer.launch(installJob{
		id: id, asset: filename, dir: dir, log: logPath,
		receipt: filepath.Join(s.root, "logs", id+".result"),
	})
}

func (s *Service) advance(id, from, phase, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobID != id || s.status.State != from {
		return ErrBusy
	}
	next := s.status
	next.State, next.Message = phase, message
	return s.commitLocked(next)
}

func appendLog(filename, message string) {
	if file, err := os.OpenFile(filename, os.O_WRONLY|os.O_APPEND, 0600); err == nil {
		fmt.Fprintln(file, message)
		file.Close()
	}
}
