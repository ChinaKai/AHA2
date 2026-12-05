//go:build windows

package agyaccount

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	credentialTypeGeneric = 1
	agyCredentialTarget   = "gemini:antigravity"
)

// credentialW mirrors the Windows CREDENTIAL structure.
type credentialW struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        uint64
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

var (
	advapi32      = windows.NewLazySystemDLL("advapi32.dll")
	procCredReadW = advapi32.NewProc("CredReadW")
	procCredFree  = advapi32.NewProc("CredFree")
)

// readLocalToken reads the Generic credential agy keeps in the AHA server
// user's Windows Credential Manager. The blob is returned unmodified; callers
// validate and encrypt it. Nothing is logged.
func readLocalToken() ([]byte, error) {
	target, err := windows.UTF16PtrFromString(agyCredentialTarget)
	if err != nil {
		return nil, ErrLocalUnavailable
	}
	var credential *credentialW
	ok, _, callErr := procCredReadW.Call(
		uintptr(unsafe.Pointer(target)), credentialTypeGeneric, 0,
		uintptr(unsafe.Pointer(&credential)),
	)
	if ok == 0 {
		if errors.Is(callErr, windows.ERROR_NOT_FOUND) {
			return nil, ErrLocalUnavailable
		}
		return nil, ErrLocalRead
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(credential)))
	if credential == nil || credential.CredentialBlobSize == 0 {
		return nil, ErrLocalRead
	}
	if credential.CredentialBlobSize > MaxTokenBytes {
		return nil, ErrLocalRead
	}
	user := ""
	if credential.UserName != nil {
		user = windows.UTF16PtrToString(credential.UserName)
	}
	blob := unsafe.Slice(credential.CredentialBlob, credential.CredentialBlobSize)
	data := make([]byte, len(blob))
	copy(data, blob)
	return parseLocalCredential(user, data)
}
