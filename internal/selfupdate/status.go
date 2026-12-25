package selfupdate

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ChinaKai/AHA2/internal/instancelock"
)

const statusLimit = 64 << 10

var (
	errStatusChanged = fmt.Errorf("%w: status.json changed since last read", ErrBusy)
	errInvalidStatus = errors.New("invalid self-update status")
)

type failedUpdate struct {
	detail  string
	cleanup bool
}

type savedStatus struct {
	Status
	JobID string `json:"job_id,omitempty"`
}

// os.Open on Windows doesn't share delete access. Close this handle before
// reconciliation or a compare-and-replace can block its own rename.
func readStatusFile(filename string) ([]byte, error) {
	var body []byte
	err := statusIO(func() error {
		file, err := os.Open(filename)
		if err != nil {
			return err
		}
		body, err = io.ReadAll(io.LimitReader(file, statusLimit+1))
		return errors.Join(err, file.Close())
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read self-update status %s: %w", filename, err)
	}
	if len(body) > statusLimit {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", errInvalidStatus, filename, statusLimit)
	}
	return body, nil
}

// Read the initial revision only until we have a validated snapshot. After
// that, taking another writer's bytes as our own would defeat the comparison.
func (s *Service) loadStatusLocked() error {
	body, err := readStatusFile(filepath.Join(s.root, "status.json"))
	if err != nil || body == nil {
		return err
	}
	var saved savedStatus
	if err := json.Unmarshal(body, &saved); err != nil {
		return fmt.Errorf("%w: read status.json: %w", errInvalidStatus, err)
	}
	if saved.JobID != "" {
		id, err := hex.DecodeString(saved.JobID)
		if err != nil || len(id) != 12 || !validTag(saved.TargetVersion) {
			return fmt.Errorf("%w: invalid job in status.json", errInvalidStatus)
		}
	} else if running(saved.State) {
		return fmt.Errorf("%w: missing job in status.json", errInvalidStatus)
	}
	switch saved.State {
	case Idle, Failed, Succeeded, Checking, Downloading, Verifying, Installing, Restarting:
	default:
		return fmt.Errorf("%w: unknown state in status.json", errInvalidStatus)
	}
	s.status, s.jobID, s.persisted = saved.Status, saved.JobID, body
	return nil
}

func (s *Service) reconcileLocked() {
	if errors.Is(s.statusErr, errStatusChanged) || errors.Is(s.statusErr, errInvalidStatus) {
		return
	}
	// Each caller gets one bounded attempt. Re-evaluate receipts before
	// retrying success: an installer failure may have arrived meanwhile.
	s.statusErr = nil
	if s.restorePending {
		if s.statusErr = s.loadStatusLocked(); s.statusErr != nil {
			return
		}
		s.restorePending = false
		switch s.status.State {
		case Checking, Downloading, Verifying:
			s.commitFailureLocked(failedUpdate{detail: "上次升级在下载或校验时被服务重启中断，请重试。", cleanup: true})
			return
		}
	}
	if s.pendingFailure != nil {
		s.commitFailureLocked(*s.pendingFailure)
		return
	}
	if s.status.State != Installing && s.status.State != Restarting {
		return
	}
	receipt := filepath.Join(s.root, "logs", s.jobID+".result")
	data, err := readStatusFile(receipt)
	if err != nil {
		s.statusErr = err
		return
	}
	if data != nil {
		if message := strings.TrimSpace(string(data)); message != "0" {
			if message == "" {
				message = "安装器返回了空结果。"
			}
			s.commitFailureLocked(failedUpdate{detail: message})
			return
		}
	}
	if order, ok := compareVersions(s.config.Version, s.status.TargetVersion); ok && order >= 0 {
		next := s.status
		next.State, next.Message, next.Error = Succeeded, "新版本已上线", ""
		s.statusErr = s.commitLocked(next)
		return
	}
	// A successful installer must still be followed by the new server.
	if data != nil {
		if info, err := os.Stat(receipt); err == nil && time.Since(info.ModTime()) >= 2*time.Minute {
			s.commitFailureLocked(failedUpdate{detail: "安装器已退出，但服务没有以目标版本恢复。"})
			return
		}
	}
	if updated := s.status.UpdatedAt; updated != nil && time.Since(*updated) > installTimeout+2*time.Minute && !s.workerActive {
		s.commitFailureLocked(failedUpdate{detail: "等待安装器或目标版本启动超时。", cleanup: true})
		return
	}
	if _, err := os.Stat(receipt + ".started"); err == nil && s.status.State != Restarting {
		next := s.status
		next.State, next.Message = Restarting, "AHA2 正在安装并重启"
		s.statusErr = s.commitLocked(next)
	}
}

// A failed launcher need not leave a receipt. Keep its exact result until
// committed, without publishing it or allowing a new job in the meantime.
func (s *Service) commitFailureLocked(failure failedUpdate) {
	next := s.status
	next.State, next.Message, next.Error = Failed, "升级失败", failure.detail
	s.statusErr = s.commitLocked(next)
	if s.statusErr != nil {
		s.pendingFailure = &failure
		return
	}
	s.pendingFailure = nil
	if failure.cleanup && s.jobID != "" {
		s.cleanJob(s.jobDir(next.TargetVersion, s.jobID))
	}
}

func (s *Service) commitLocked(next Status) error {
	now := time.Now().UTC()
	next.UpdatedAt = &now
	if err := s.persist(next, s.jobID); err != nil {
		return err
	}
	s.status = next
	return nil
}

func (s *Service) persist(status Status, id string) (err error) {
	filename := filepath.Join(s.root, "status.json")
	defer func() {
		if err != nil {
			s.config.Logger.Error("persist self-update status", "job_id", id, "state", status.State,
				"target", status.TargetVersion, "path", filename, "error", err)
		}
	}()
	body, err := json.Marshal(savedStatus{Status: status, JobID: id})
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if len(body) > statusLimit {
		return fmt.Errorf("self-update status exceeds %d bytes", statusLimit)
	}

	// The server owns the data directory lock. Use a separate, short lock
	// under self-update for the entire comparison and replacement, including
	// retries. A late worker must still own the exact revision it read.
	var lock *instancelock.Lock
	err = statusIO(func() error {
		var lockErr error
		lock, lockErr = instancelock.Acquire(s.root)
		return lockErr
	})
	if errors.Is(err, instancelock.ErrHeld) {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := readStatusFile(filename)
	if err != nil {
		return err
	}
	if (current == nil) != (s.persisted == nil) || !bytes.Equal(current, s.persisted) {
		return errStatusChanged
	}
	if err := writeAtomicWithReplace(filename, body, func(src, dst string) error {
		return statusIO(func() error { return os.Rename(src, dst) })
	}); err != nil {
		return err
	}
	s.persisted = body
	return nil
}

func statusIO(op func() error) error {
	return retryStatusOperation(op, runtime.GOOS == "windows")
}

// Win32 ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION and ERROR_LOCK_VIOLATION
// can all come from short-lived handles. Do not interpret Unix errno as Win32.
func transientStatusError(err error, windows bool) bool {
	const (
		accessDenied     = syscall.Errno(5)
		sharingViolation = syscall.Errno(32)
		lockViolation    = syscall.Errno(33)
	)
	if errors.Is(err, instancelock.ErrHeld) {
		return true
	}
	return windows && (errors.Is(err, accessDenied) || errors.Is(err, sharingViolation) || errors.Is(err, lockViolation))
}

// Only acquisition and individual file operations use backoff. A changed
// revision is detected after acquisition and never enters this retry loop.
func retryStatusOperation(op func() error, windows bool) error {
	for attempt := 1; ; attempt++ {
		err := op()
		if err == nil || !transientStatusError(err, windows) {
			return err
		}
		if attempt == 6 {
			return fmt.Errorf("self-update status after %d attempts (check file sharing and access): %w", attempt, err)
		}
		time.Sleep(5 * time.Millisecond << (attempt - 1))
	}
}

func writeJSONFile(filename string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeAtomic(filename, append(body, '\n'))
}

func writeAtomic(filename string, data []byte) error {
	return writeAtomicWithReplace(filename, data, os.Rename)
}

func writeAtomicWithReplace(filename string, data []byte, replace func(string, string) error) error {
	file, err := os.CreateTemp(filepath.Dir(filename), ".self-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return replace(file.Name(), filename)
}
