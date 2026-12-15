package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const codexEncryptedPrefix = "codex-aes-gcm-v1:"

func isCodexCredential(ref string) bool {
	id, ok := strings.CutPrefix(ref, "codex-account/")
	id, auth := strings.CutSuffix(id, "/auth")
	return ok && auth && id != "" && !strings.Contains(id, "/")
}

func isAgyCredential(ref string) bool {
	return strings.HasPrefix(ref, "agy-account/")
}

func isClaudeCredential(ref string) bool { return strings.HasPrefix(ref, "claude-account/") }

func isPrivateCredential(ref string) bool {
	return isAgyCredential(ref) || isClaudeCredential(ref) || isFeishuWebhook(ref)
}

func accountEncryptedPrefix(ref string) string {
	if isFeishuWebhook(ref) {
		return "feishu-webhook-aes-gcm-v1:"
	}
	if isClaudeCredential(ref) {
		return "claude-aes-gcm-v1:"
	}
	if isAgyCredential(ref) {
		return "agy-aes-gcm-v1:"
	}
	return codexEncryptedPrefix
}

func (s *FileStore) decryptAccountCredential(ref, encoded string) (string, error) {
	aead, err := s.accountAEAD(false)
	if err != nil {
		return "", err
	}
	sealed, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	plain, err := aead.Open(nil, nil, sealed, []byte(ref))
	return string(plain), err
}

func (s *FileStore) encryptAccountCredential(ref, value string, createKey bool) (string, error) {
	aead, err := s.accountAEAD(createKey)
	if err != nil {
		return "", err
	}
	sealed := aead.Seal(nil, nil, []byte(value), []byte(ref))
	return accountEncryptedPrefix(ref) + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *FileStore) accountAEAD(create bool) (cipher.AEAD, error) {
	if s.accountCipher != nil {
		return s.accountCipher, nil
	}
	path := s.path + ".key"
	key, err := os.ReadFile(path)
	if create && errors.Is(err, os.ErrNotExist) {
		key, err = createAccountKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("load account credential key: %w", err)
	}
	if len(key) != 32 {
		return nil, errors.New("invalid account credential key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	s.accountCipher, err = cipher.NewGCMWithRandomNonce(block)
	return s.accountCipher, err
}

func createAccountKey(path string) ([]byte, error) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	temp, err := os.CreateTemp(filepath.Dir(path), "secrets-*.key")
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(key)
	err = errors.Join(writeErr, temp.Sync(), temp.Close())
	if err != nil {
		return nil, err
	}
	// Publish only after the key has been written and keep any key published by
	// another opener of the same store.
	if err := os.Link(temp.Name(), path); errors.Is(err, os.ErrExist) {
		return os.ReadFile(path)
	} else if err != nil {
		return nil, err
	}
	return key, nil
}
