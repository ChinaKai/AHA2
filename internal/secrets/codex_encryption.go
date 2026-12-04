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

func (s *FileStore) decryptCodexCredentials() error {
	for ref, value := range s.values {
		encoded, encrypted := strings.CutPrefix(value, codexEncryptedPrefix)
		if !isCodexCredential(ref) || !encrypted {
			continue
		}
		aead, err := s.codexAEAD(false)
		if err != nil {
			return err
		}
		sealed, err := base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return errors.New("invalid encrypted Codex credential")
		}
		plain, err := aead.Open(nil, nil, sealed, []byte(ref))
		if err != nil {
			return errors.New("unable to decrypt Codex credential")
		}
		s.values[ref] = string(plain)
	}
	return nil
}

func (s *FileStore) encryptCodexCredentials(disk map[string]string) error {
	for ref, value := range disk {
		if !isCodexCredential(ref) {
			continue
		}
		aead, err := s.codexAEAD(true)
		if err != nil {
			return err
		}
		sealed := aead.Seal(nil, nil, []byte(value), []byte(ref))
		disk[ref] = codexEncryptedPrefix + base64.RawStdEncoding.EncodeToString(sealed)
	}
	return nil
}

func (s *FileStore) codexAEAD(create bool) (cipher.AEAD, error) {
	if s.codexCipher != nil {
		return s.codexCipher, nil
	}
	path := s.path + ".key"
	key, err := os.ReadFile(path)
	if create && errors.Is(err, os.ErrNotExist) {
		key, err = createCodexKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("load Codex credential key: %w", err)
	}
	if len(key) != 32 {
		return nil, errors.New("invalid Codex credential key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	s.codexCipher, err = cipher.NewGCMWithRandomNonce(block)
	return s.codexCipher, err
}

func createCodexKey(path string) ([]byte, error) {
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
