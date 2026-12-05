package secrets

import "errors"

// Agy credentials are available only through these methods. Generic secret
// lookups also serve environment references, which must not resolve them.
func (s *FileStore) AgyCredential(ref string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !isAgyCredential(ref) {
		return "", false
	}
	value, ok := s.values[ref]
	return value, ok
}

func (s *FileStore) PutAgyCredential(ref, value string) error {
	if !isAgyCredential(ref) || value == "" {
		return errors.New("invalid agy credential")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putLocked(map[string]string{ref: value})
}

func (s *FileStore) DeleteAgyCredential(ref string) error {
	if !isAgyCredential(ref) {
		return errors.New("invalid agy credential reference")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteLocked([]string{ref})
}

func (s *FileStore) AgyCredentialRefs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var refs []string
	for ref := range s.diskValues {
		if isAgyCredential(ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}
