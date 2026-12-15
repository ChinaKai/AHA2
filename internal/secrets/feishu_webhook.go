package secrets

import (
	"errors"
	"strings"
)

func isFeishuWebhook(ref string) bool { return strings.HasPrefix(ref, "feishu-webhook/") }

// Only the channel sender reads these values. Lifecycle reset uses DeleteMany
// with opaque references, just as it does for the other channel credentials.
func (s *FileStore) FeishuWebhook(ref string) (string, bool) {
	if !isFeishuWebhook(ref) {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	value, ok := s.values[ref]
	return value, ok
}

func (s *FileStore) PutFeishuWebhook(ref, value string) error {
	if !isFeishuWebhook(ref) || value == "" {
		return errors.New("invalid webhook credential")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putLocked(map[string]string{ref: value})
}
