package agyaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var (
	ErrLocalSwitchUnsupported = errors.New("switching the local agy login is only supported on Windows")
	ErrLocalSwitchBusy        = errors.New("an agy quota check or local login switch is already running")
	ErrLocalSwitchTarget      = errors.New("the selected agy account or its credential is unavailable")
	ErrLocalSwitchSource      = errors.New("the current local account's AHA credential is missing or invalid")
	ErrLocalTokenDiverged     = errors.New("the local and AHA credentials have different refresh tokens; resolve the two logins before switching")
	ErrLocalTokenAmbiguous    = errors.New("the local and AHA credentials differ but expire at the same time; resolve the two logins before switching")
	ErrLocalWrite             = errors.New("could not write the local agy login; the original login was verified")
	ErrLocalVerify            = errors.New("the new local agy login could not be verified; the original login was restored")
	ErrLocalRollback          = errors.New("critical: could not verify restoration of the original local agy login; close agy and sign in again as the original account on the Windows host")
)

type LocalSwitch struct {
	LocalLogin LocalLogin `json:"local_login"`
	SwitchedAt *time.Time `json:"switched_at"`
}

type agyAccountReader interface {
	AgyAccount(context.Context, string) (domain.AgyAccount, error)
	ListAgyAccounts(context.Context) ([]domain.AgyAccount, error)
}

type agyCredentialReader interface {
	AgyCredential(string) (string, bool)
}

type agyCredentialStore interface {
	agyCredentialReader
	PutAgyCredential(string, string) error
}

func (m *Manager) CanSwitchLocal() bool { return m.localWriter != nil || localCredentialWriteSupported }

type SwitchConfirmation struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// SwitchLocal changes the default login of the AHA server user. A Turn using
// a catalog account still obtains its credential through PrepareProfile.
func (m *Manager) SwitchLocal(ctx context.Context, targetID string, confirmed SwitchConfirmation) (LocalSwitch, error) {
	return m.switchLocal(ctx, targetID, m.store, m.secrets, confirmed)
}

func (m *Manager) switchLocal(ctx context.Context, targetID string, accounts agyAccountReader, credentials agyCredentialStore, confirmed SwitchConfirmation) (LocalSwitch, error) {
	writer := m.localWriter
	if writer == nil {
		if !localCredentialWriteSupported {
			return LocalSwitch{}, ErrLocalSwitchUnsupported
		}
		writer = writeLocalToken
	}
	if !m.usageMu.TryLock() {
		return LocalSwitch{}, ErrLocalSwitchBusy
	}
	defer m.usageMu.Unlock()

	// Neither a Turn nor a managed probe may rotate the target under us.
	release, err := m.lockAccount(ctx, targetID, false)
	if err != nil {
		return LocalSwitch{}, err
	}
	defer release()

	// Read the target email now to detect a no-op. Read its credential after source sync.
	target, err := readAvailableAccount(ctx, targetID, accounts)
	if errors.Is(err, ErrAccountUnavailable) {
		return LocalSwitch{}, ErrLocalSwitchTarget
	}
	if err != nil {
		return LocalSwitch{}, err
	}
	targetEmail := normalizeEmail(target.Email)
	if targetEmail == "" || targetEmail != normalizeEmail(confirmed.Target) {
		return LocalSwitch{}, ErrLocalSwitchTarget
	}
	original, err := m.localToken()
	if err != nil {
		if errors.Is(err, ErrLocalUnavailable) {
			return LocalSwitch{}, ErrLocalUnavailable
		}
		return LocalSwitch{}, ErrLocalRead
	}
	localIdentity, err := parseToken(original)
	if err != nil {
		return LocalSwitch{}, ErrLocalRead
	}

	sameLogin := localIdentity.email == targetEmail
	if !sameLogin {
		if localIdentity.email != normalizeEmail(confirmed.Source) {
			return LocalSwitch{}, ErrLocalLoginChanged
		}
		source, unlock, err := m.lockAccountByEmail(ctx, localIdentity.email, accounts)
		if err != nil {
			return LocalSwitch{}, err
		}
		defer unlock()
		if source.ID != "" {
			if err := m.syncLocalSwitchSource(ctx, credentials, source, original, localIdentity); err != nil {
				return LocalSwitch{}, err
			}
		}
	}
	stored, ok := credentials.AgyCredential(target.CredentialRef)
	if !ok {
		return LocalSwitch{}, ErrLocalSwitchTarget
	}
	targetToken := []byte(stored)
	targetIdentity, err := parseToken(targetToken)
	if err != nil || targetIdentity.email != targetEmail {
		return LocalSwitch{}, ErrLocalSwitchTarget
	}
	result := LocalSwitch{LocalLogin: LocalLogin{Email: targetEmail, AccountID: target.ID}}
	if sameLogin {
		return result, nil
	}
	if len(targetToken) > maxLocalCredentialBytes {
		return LocalSwitch{}, ErrLocalSwitchTarget
	}
	if err := ctx.Err(); err != nil {
		return LocalSwitch{}, err
	}
	if err := m.replaceLocalToken(writer, bytes.Clone(original), targetToken, localIdentity.email, targetEmail); err != nil {
		return LocalSwitch{}, err
	}
	now := m.now().UTC()
	result.SwitchedAt = &now
	return result, nil
}

func (m *Manager) syncLocalSwitchSource(ctx context.Context, credentials agyCredentialStore, source domain.AgyAccount, local []byte, localIdentity tokenIdentity) error {
	stored, ok := credentials.AgyCredential(source.CredentialRef)
	if !ok {
		return ErrLocalSwitchSource
	}
	saved := []byte(stored)
	identity, err := parseToken(saved)
	if err != nil || identity.email != localIdentity.email {
		return ErrLocalSwitchSource
	}
	switch {
	case identity.expiry.After(localIdentity.expiry):
		return nil
	case identity.expiry.Equal(localIdentity.expiry):
		if sameTokenJSON(local, saved) {
			return nil
		}
		return ErrLocalTokenAmbiguous
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := credentials.PutAgyCredential(source.CredentialRef, string(local)); err != nil {
		return ErrAccountStore
	}
	if m.store != nil && m.store.NoteNativeRefresh(ctx, "agy", source.ID, source.CredentialRef, time.Now().UTC()) != nil {
		return ErrAccountStore
	}
	return nil
}

// Account credentials can come from different writers with different JSON
// formatting. Compare the full decoded documents when expiries are equal.
func sameTokenJSON(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var left, right any
	ld, rd := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	ld.UseNumber()
	rd.UseNumber()
	return ld.Decode(&left) == nil && rd.Decode(&right) == nil && reflect.DeepEqual(left, right)
}

func (m *Manager) replaceLocalToken(write func([]byte) error, original, target []byte, originalEmail, targetEmail string) error {
	writeErr := write(target)
	readback, readErr := m.localToken()
	if writeErr == nil && readErr == nil && matchesLocalToken(readback, target, targetEmail) {
		return nil
	}
	failure := ErrLocalVerify
	if writeErr != nil {
		failure = ErrLocalWrite
		if readErr == nil && matchesLocalToken(readback, original, originalEmail) {
			return failure
		}
	}

	// Complete recovery even when the HTTP request is cancelled.
	_ = write(original)
	restored, err := m.localToken()
	if err != nil || !matchesLocalToken(restored, original, originalEmail) {
		return ErrLocalRollback
	}
	return failure
}

func matchesLocalToken(readback, expected []byte, email string) bool {
	identity, err := parseToken(readback)
	return err == nil && identity.email == email && bytes.Equal(readback, expected)
}
