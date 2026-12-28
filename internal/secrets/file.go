package secrets

import (
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type FileStore struct {
	mu            sync.RWMutex
	path          string
	values        map[string]string
	diskValues    map[string]string
	accountCipher cipher.AEAD
	revisions     map[string]uint64
}

func Open(path string) (*FileStore, error) {
	if path == "" {
		return nil, fmt.Errorf("secret store path is required")
	}
	store := &FileStore{path: path, diskValues: map[string]string{}}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &store.diskValues); err != nil {
			return nil, fmt.Errorf("decode secret store: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read secret store: %w", err)
	}
	if store.diskValues == nil {
		store.diskValues = map[string]string{}
	}
	store.loadAccountCredentials()
	return store, nil
}

func (s *FileStore) PutMany(values map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ref := range values {
		if isPrivateCredential(ref) {
			return errors.New("managed account credentials require the account store")
		}
	}
	return s.putLocked(values)
}

func (s *FileStore) Get(key string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if isPrivateCredential(key) {
		return "", false
	}
	value, ok := s.values[key]
	return value, ok
}

func (s *FileStore) DeleteMany(keys []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		if isPrivateCredential(key) && !isFeishuWebhook(key) {
			return errors.New("managed account credentials require the account store")
		}
	}
	return s.deleteLocked(keys)
}

func (s *FileStore) deleteLocked(keys []string) error {
	next := maps.Clone(s.values)
	disk := maps.Clone(s.diskValues)
	changed := false
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, ok := disk[key]; ok {
			delete(next, key)
			delete(disk, key)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := s.persistLocked(next, disk); err != nil {
		return err
	}
	for _, key := range keys {
		if key != "" {
			s.advance(key)
		}
	}
	return nil
}

func (s *FileStore) Resolve(names []string) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make(map[string]string, len(names))
	for _, name := range names {
		if value := s.values[name]; value != "" && !isPrivateCredential(name) {
			result[name] = value
		}
	}
	return result
}

func (s *FileStore) putLocked(values map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create secret directory: %w", err)
	}
	next := maps.Clone(s.values)
	disk := maps.Clone(s.diskValues)
	// Keep unreadable ciphertext available for recovery. Only create a new key
	// when every unreadable entry has been explicitly replaced or deleted.
	createKey := true
	for ref := range disk {
		if _, readable := s.values[ref]; !readable && values[ref] == "" {
			createKey = false
			break
		}
	}
	for ref, value := range values {
		if ref == "" || value == "" {
			continue
		}
		next[ref], disk[ref] = value, value
		if isCodexCredential(ref) || isPrivateCredential(ref) {
			sealed, err := s.encryptAccountCredential(ref, value, createKey)
			if err != nil {
				return err
			}
			disk[ref] = sealed
		}
	}
	if err := s.persistLocked(next, disk); err != nil {
		return err
	}
	for key, v := range values {
		if key != "" && v != "" {
			s.advance(key)
		}
	}
	return nil
}

func (s *FileStore) persistLocked(next, disk map[string]string) error {
	data, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return fmt.Errorf("encode secret store: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(s.path), filepath.Base(s.path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary secret store: %w", err)
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(data)
	if err := errors.Join(writeErr, temp.Sync(), temp.Close()); err != nil {
		return fmt.Errorf("write secret store: %w", err)
	}
	if err := os.Rename(temp.Name(), s.path); err != nil {
		return fmt.Errorf("replace secret store: %w", err)
	}
	s.values = next
	s.diskValues = disk
	return nil
}

func (s *FileStore) loadAccountCredentials() {
	s.values = maps.Clone(s.diskValues)
	legacy := map[string]string{}
	unavailable := 0
	for ref, value := range s.diskValues {
		if !isCodexCredential(ref) && !isPrivateCredential(ref) {
			continue
		}
		encoded, encrypted := strings.CutPrefix(value, accountEncryptedPrefix(ref))
		if !encrypted {
			if isPrivateCredential(ref) {
				delete(s.values, ref)
				unavailable++
				continue
			}
			if value != "" {
				legacy[ref] = value
			}
			continue
		}
		decoded, err := s.decryptAccountCredential(ref, encoded)
		if err != nil {
			delete(s.values, ref)
			unavailable++
			continue
		}
		s.values[ref] = decoded
	}
	if unavailable != 0 {
		slog.Warn("Some account credentials could not be decrypted", "accounts", unavailable)
	}
	if len(legacy) != 0 {
		if err := s.putLocked(legacy); err != nil {
			slog.Warn("Could not migrate legacy Codex credentials to encrypted storage", "accounts", len(legacy))
		}
	}
}
