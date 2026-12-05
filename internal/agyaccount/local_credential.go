package agyaccount

import "strings"

// localCredentialUser is the Windows Credential Manager user agy writes.
const localCredentialUser = "antigravity"

// CRED_MAX_CREDENTIAL_BLOB_SIZE in wincred.h.
const maxLocalCredentialBytes = 5 * 512

// parseLocalCredential validates the user and size of a credential blob before
// it is parsed as a native token. It is shared by the Windows reader and by
// tests that cannot call CredRead.
func parseLocalCredential(user string, blob []byte) ([]byte, error) {
	if len(blob) == 0 || len(blob) > MaxTokenBytes {
		return nil, ErrLocalRead
	}
	user = strings.TrimSpace(user)
	if user != "" && !strings.EqualFold(user, localCredentialUser) {
		return nil, ErrLocalRead
	}
	return blob, nil
}
