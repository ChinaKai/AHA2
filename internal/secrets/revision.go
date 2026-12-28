package secrets

import "errors"

var ErrRevisionChanged = errors.New("credential changed during operation")

// Revisions are scoped to one open FileStore. They are never serialized.
// Both bundle writes and local rotations pass through the same mutex.
// Keep the counter on deletion so that deleting and recreating an identical
// value cannot make an old operation valid again.
func (s *FileStore) Revision(ref string) uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.revisions[ref]
}

func (s *FileStore) advance(ref string) {
	if s.revisions == nil {
		s.revisions = make(map[string]uint64)
	}
	s.revisions[ref]++
}

func (s *FileStore) ReplaceIfVersion(ref string, version uint64, value string) error {
	if isPrivateCredential(ref) {
		return ErrRevisionChanged
	}
	return s.replaceIfVersion(ref, version, value)
}

func (s *FileStore) ReplaceClaudeCredential(ref string, version uint64, value string) error {
	if !isClaudeCredential(ref) {
		return ErrRevisionChanged
	}
	return s.replaceIfVersion(ref, version, value)
}

func (s *FileStore) replaceIfVersion(ref string, version uint64, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value == "" || s.values[ref] == "" || s.revisions[ref] != version {
		return ErrRevisionChanged
	}
	return s.putLocked(map[string]string{ref: value})
}
