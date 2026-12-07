package secrets

import "errors"

// Claude credentials are available only through these methods. Generic secret
// lookups also serve environment references, which must not resolve them.
func (s *FileStore) ClaudeCredential(ref string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !isClaudeCredential(ref) {
		return "", false
	}
	value, ok := s.values[ref]
	return value, ok
}

func (s *FileStore) PutClaudeCredential(ref, value string) error {
	if !isClaudeCredential(ref) || value == "" {
		return errors.New("invalid Claude credential")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putLocked(map[string]string{ref: value})
}

func (s *FileStore) DeleteClaudeCredential(ref string) error {
	if !isClaudeCredential(ref) {
		return errors.New("invalid Claude credential reference")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteLocked([]string{ref})
}

func (s *FileStore) ClaudeCredentialRefs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var refs []string
	for ref := range s.diskValues {
		if isClaudeCredential(ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}
