//go:build windows

package agyaccount

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	credentialTypeGeneric         = 1
	credentialPersistLocalMachine = 2
	agyCredentialTarget           = "gemini:antigravity"
	localCredentialWriteSupported = true
)

// credentialW mirrors the Windows CREDENTIAL structure.
type credentialW struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        windows.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         unsafe.Pointer
	TargetAlias        *uint16
	UserName           *uint16
}

var (
	advapi32       = windows.NewLazySystemDLL("advapi32.dll")
	procCredReadW  = advapi32.NewProc("CredReadW")
	procCredWriteW = advapi32.NewProc("CredWriteW")
	procCredFree   = advapi32.NewProc("CredFree")
)

// readLocalToken reads the Generic credential agy keeps in the AHA server
// user's Windows Credential Manager. The blob is returned unmodified; callers
// validate and encrypt it. Nothing is logged.
func readLocalToken() ([]byte, error) {
	target, err := windows.UTF16PtrFromString(agyCredentialTarget)
	if err != nil {
		return nil, ErrLocalUnavailable
	}
	if err := procCredReadW.Find(); err != nil {
		return nil, ErrLocalRead
	}
	var credential *credentialW
	ok, _, callErr := syscall.SyscallN(procCredReadW.Addr(),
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
	if credential == nil || credential.CredentialBlob == nil || credential.CredentialBlobSize == 0 {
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

func writeLocalToken(blob []byte) error {
	if len(blob) == 0 || len(blob) > maxLocalCredentialBytes {
		return ErrLocalWrite
	}
	target, _ := windows.UTF16PtrFromString(agyCredentialTarget)
	user, _ := windows.UTF16PtrFromString(localCredentialUser)
	credential := credentialW{
		Type: credentialTypeGeneric, TargetName: target, UserName: user,
		CredentialBlobSize: uint32(len(blob)), CredentialBlob: &blob[0],
		Persist: credentialPersistLocalMachine,
	}
	if err := procCredWriteW.Find(); err != nil {
		return ErrLocalWrite
	}
	ok, _, _ := syscall.SyscallN(procCredWriteW.Addr(), uintptr(unsafe.Pointer(&credential)), 0)
	runtime.KeepAlive(credential)
	if ok == 0 {
		return ErrLocalWrite
	}
	return nil
}
