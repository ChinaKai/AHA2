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
		return nil, fmt.Errorf("self-update file %s exceeds %d bytes", filename, statusLimit)
	}
	return body, nil
}

func (s *Service) restore() error {
	body, err := readStatusFile(filepath.Join(s.root, "status.json"))
	if err != nil || body == nil {
		return err
	}
	var saved savedStatus
	if err := json.Unmarshal(body, &saved); err != nil {
		return fmt.Errorf("read self-update status: %w", err)
	}
	if saved.JobID != "" {
		id, err := hex.DecodeString(saved.JobID)
		if err != nil || len(id) != 12 || !validTag(saved.TargetVersion) {
			return errors.New("invalid self-update job in status.json")
		}
	} else if running(saved.State) {
		return errors.New("missing self-update job in status.json")
	}
	s.status, s.jobID, s.persisted = saved.Status, saved.JobID, body
	switch saved.State {
	case Idle, Failed, Succeeded:
	case Checking, Downloading, Verifying:
		s.setTerminalLocked(Failed, "升级失败", "上次升级在下载或校验时被服务重启中断，请重试。")
		if saved.JobID != "" && s.statusErr == nil {
			s.cleanJob(s.jobDir(saved.TargetVersion, saved.JobID))
		}
	case Installing, Restarting:
		s.reconcileLocked()
	default:
		return errors.New("unknown self-update state in status.json")
	}
	return s.statusErr
}

func (s *Service) reconcileLocked() {
	if s.statusErr != nil || (s.status.State != Installing && s.status.State != Restarting) {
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
			s.setTerminalLocked(Failed, "升级失败", message)
			return
		}
	}
	if order, ok := compareVersions(s.config.Version, s.status.TargetVersion); ok && order >= 0 {
		s.setTerminalLocked(Succeeded, "新版本已上线", "")
		return
	}
	// A successful installer must still be followed by the new server.
	if data != nil {
		if info, err := os.Stat(receipt); err == nil && time.Since(info.ModTime()) >= 2*time.Minute {
			s.setTerminalLocked(Failed, "升级失败", "安装器已退出，但服务没有以目标版本恢复。")
			return
		}
	}
	if updated := s.status.UpdatedAt; updated != nil && time.Since(*updated) > installTimeout+2*time.Minute && !s.workerActive {
		s.setTerminalLocked(Failed, "升级失败", "等待安装器或目标版本启动超时。")
		if s.statusErr == nil {
			s.cleanJob(s.jobDir(s.status.TargetVersion, s.jobID))
		}
		return
	}
	if _, err := os.Stat(receipt + ".started"); err == nil && s.status.State != Restarting {
		next := s.status
		next.State, next.Message = Restarting, "AHA2 正在安装并重启"
		s.statusErr = s.commitLocked(next)
	}
}

func (s *Service) setTerminalLocked(state, message, detail string) {
	next := s.status
	next.State, next.Message, next.Error = state, message, detail
	s.statusErr = s.commitLocked(next)
}

// A failed transition must not become a successful snapshot or permit a
// second install. Surface the error until a fresh restore reads durable state.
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
	lock, err := instancelock.Acquire(s.root)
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
		return fmt.Errorf("%w: status.json changed since last read", ErrBusy)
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
	if runtime.GOOS == "windows" {
		return retryWindowsStatusIO(op)
	}
	return op()
}

// Win32 ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION and ERROR_LOCK_VIOLATION
// can all come from short-lived handles. Errno values are Windows-only here.
func retryWindowsStatusIO(op func() error) error {
	const (
		accessDenied     = syscall.Errno(5)
		sharingViolation = syscall.Errno(32)
		lockViolation    = syscall.Errno(33)
	)
	for attempt := 1; ; attempt++ {
		err := op()
		if err == nil || !(errors.Is(err, accessDenied) || errors.Is(err, sharingViolation) || errors.Is(err, lockViolation)) {
			return err
		}
		if attempt == 6 {
			return fmt.Errorf("Windows self-update status after %d attempts (check file sharing and access): %w", attempt, err)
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
