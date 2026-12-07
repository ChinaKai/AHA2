package selfupdate

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type savedStatus struct {
	Status
	JobID string `json:"job_id,omitempty"`
}

func (s *Service) restore() error {
	filename := filepath.Join(s.root, "status.json")
	file, err := os.Open(filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	body, err := readBounded(file, 64<<10)
	if err != nil {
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
	s.status, s.jobID = saved.Status, saved.JobID
	switch saved.State {
	case Idle, Failed, Succeeded:
	case Checking, Downloading, Verifying:
		if saved.JobID != "" {
			s.cleanJob(s.jobDir(saved.TargetVersion, saved.JobID))
		}
		s.setTerminalLocked(Failed, "升级失败", "上次升级在下载或校验时被服务重启中断，请重试。")
	case Installing, Restarting:
		s.reconcileLocked()
	default:
		return errors.New("unknown self-update state in status.json")
	}
	return nil
}

func (s *Service) reconcileLocked() {
	if s.status.State != Installing && s.status.State != Restarting {
		return
	}
	if order, ok := compareVersions(s.config.Version, s.status.TargetVersion); ok && order >= 0 {
		s.setTerminalLocked(Succeeded, "新版本已上线", "")
		return
	}

	receipt := filepath.Join(s.root, "logs", s.jobID+".result")
	if data, err := os.ReadFile(receipt); err == nil {
		message := strings.TrimSpace(string(data))
		if message != "0" {
			s.setTerminalLocked(Failed, "升级失败", message)
			return
		}
		// A successful installer must still be followed by the new server.
		if info, err := os.Stat(receipt); err == nil && time.Since(info.ModTime()) >= 2*time.Minute {
			s.setTerminalLocked(Failed, "升级失败", "安装器已退出，但服务没有以目标版本恢复。")
			return
		}
	}
	if updated := s.status.UpdatedAt; updated != nil && time.Since(*updated) > installTimeout+2*time.Minute && !s.workerActive {
		s.cleanJob(s.jobDir(s.status.TargetVersion, s.jobID))
		s.setTerminalLocked(Failed, "升级失败", "等待安装器或目标版本启动超时。")
		return
	}
	if _, err := os.Stat(receipt + ".started"); err == nil && s.status.State != Restarting {
		s.status.State, s.status.Message = Restarting, "AHA2 正在安装并重启"
		s.persistProgressLocked()
	}
}

func (s *Service) setTerminalLocked(state, message, detail string) {
	s.status.State, s.status.Message, s.status.Error = state, message, detail
	s.persistProgressLocked()
}

func (s *Service) persistProgressLocked() {
	now := time.Now().UTC()
	s.status.UpdatedAt = &now
	if err := s.persist(s.status, s.jobID); err != nil {
		s.config.Logger.Error("persist self-update status", "error", err)
	}
}

func (s *Service) persist(status Status, id string) error {
	return writeJSONFile(filepath.Join(s.root, "status.json"), savedStatus{Status: status, JobID: id})
}

func writeJSONFile(filename string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeAtomic(filename, append(body, '\n'))
}

func writeAtomic(filename string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(filename), ".self-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filename)
}
