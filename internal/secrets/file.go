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
	mu          sync.RWMutex
	path        string
	values      map[string]string
	diskValues  map[string]string
	codexCipher cipher.AEAD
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
	store.loadCodexCredentials()
	return store, nil
}

func (s *FileStore) PutMany(values map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putLocked(values)
}

func (s *FileStore) Get(key string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	value, ok := s.values[key]
	return value, ok
}

func (s *FileStore) DeleteMany(keys []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	return s.persistLocked(next, disk)
}

func (s *FileStore) Resolve(names []string) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make(map[string]string, len(names))
	for _, name := range names {
		if value := s.values[name]; value != "" {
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
		if isCodexCredential(ref) {
			sealed, err := s.encryptCodexCredential(ref, value, createKey)
			if err != nil {
				return err
			}
			disk[ref] = sealed
		}
	}
	return s.persistLocked(next, disk)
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

func (s *FileStore) loadCodexCredentials() {
	s.values = maps.Clone(s.diskValues)
	legacy := map[string]string{}
	unavailable := 0
	for ref, value := range s.diskValues {
		if !isCodexCredential(ref) {
			continue
		}
		encoded, encrypted := strings.CutPrefix(value, codexEncryptedPrefix)
		if !encrypted {
			if value != "" {
				legacy[ref] = value
			}
			continue
		}
		decoded, err := s.decryptCodexCredential(ref, encoded)
		if err != nil {
			delete(s.values, ref)
			unavailable++
			continue
		}
		s.values[ref] = decoded
	}
	if unavailable != 0 {
		slog.Warn("Some Codex credentials could not be decrypted", "accounts", unavailable)
	}
	if len(legacy) != 0 {
		if err := s.putLocked(legacy); err != nil {
			slog.Warn("Could not migrate legacy Codex credentials to encrypted storage", "accounts", len(legacy))
		}
	}
}
