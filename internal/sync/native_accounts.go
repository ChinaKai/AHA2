package sync

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Separate opaque objects let strict v1/v2 readers keep applying the existing
// profile and infrastructure bundles. Absence is never a deletion.
const nativePrefix = "native-account-"

type nativeEntry struct {
	Version      int       `json:"version"`
	Kind         string    `json:"kind"`
	ID           string    `json:"id"`
	Email        string    `json:"email"`
	CreatedAt    time.Time `json:"created_at"`
	DeletedAt    time.Time `json:"deleted_at,omitzero"`
	Label        string    `json:"label,omitempty"`
	LabelAt      time.Time `json:"label_at,omitzero"`
	CredentialAt time.Time `json:"credential_at,omitzero"`
	Value        string    `json:"value,omitempty"`
}

func (v nativeEntry) objectID() string {
	// Keep deletes separate so a late upsert cannot overwrite a quarantined
	// delete in older clients, which retain one conflict per object ID.
	identity := fmt.Sprintf("%s\x00%s\x00%t", v.Kind, v.ID, !v.DeletedAt.IsZero())
	return fmt.Sprintf("%s%x", nativePrefix, sha256.Sum256([]byte(identity)))
}

type NativeManagers struct {
	Agy      *agyaccount.Manager
	Claude   *claudeaccount.Manager
	renewals *agyRenewals // private to one RunOnce
}

func (m NativeManagers) lock(ctx context.Context, kind, id, email string) (func(), error) {
	if kind == "agy" && m.Agy != nil {
		return m.Agy.LockSync(ctx, id, email)
	}
	if kind == "claude" && m.Claude != nil {
		return m.Claude.LockSync(ctx, id)
	}
	return func() {}, nil
}

// FileStore intentionally denies access to these references via Get/PutMany.
type nativeSecrets interface {
	AgyCredential(string) (string, bool)
	PutAgyCredential(string, string) error
	DeleteAgyCredential(string) error
	ClaudeCredential(string) (string, bool)
	PutClaudeCredential(string, string) error
	DeleteClaudeCredential(string) error
}

type nativeBackend struct {
	read            func(string) (string, bool)
	put             func(string, string) error
	remove          func(string) error
	parse           func(string, string, string) (string, time.Time, string, error)
	status, refKind string
}

func backendFor(kind string, s nativeSecrets) nativeBackend {
	if kind == "agy" {
		return nativeBackend{s.AgyCredential, s.PutAgyCredential, s.DeleteAgyCredential, agyaccount.PortableCredential, domain.AgyAccountActive, "token"}
	}
	return nativeBackend{s.ClaudeCredential, s.PutClaudeCredential, s.DeleteClaudeCredential, claudeaccount.PortableCredential, "ready", "credential"}
}

func validNativeRef(row store.NativeAccount) bool {
	suffix, ok := strings.CutPrefix(row.CredentialRef, row.Kind+"-account/"+row.ID+"/")
	return ok && bundleIDPattern.MatchString(suffix)
}

var errNativeAccount = errors.New("native account identity or credential is invalid")
var errNativeStorage = errors.New("native account could not be saved")

type nativeCredential struct {
	value   string
	expiry  time.Time
	refresh string
}

// Email-less Claude accounts can be imported under independent IDs. Remember
// the refresh identity before erasing the secret so a late peer cannot bring
// it back under an unseen ID. This local HMAC is never a wire identifier.
func (c nativeCredential) anonymousKey(passphrase string) string {
	identity := c.refresh
	if identity == "" {
		identity = c.value
	}
	return secretBundleKey([]byte("claude-identity\x00"+identity), "local", passphrase)
}

func (b nativeBackend) credential(row store.NativeAccount) (nativeCredential, error) {
	if !validNativeRef(row) {
		return nativeCredential{}, errNativeAccount
	}
	raw, ok := b.read(row.CredentialRef)
	if !ok {
		return nativeCredential{}, errNativeStorage
	}
	value, expiry, refresh, err := b.parse(raw, row.Email, row.Label)
	return nativeCredential{value, expiry, refresh}, err
}

func (v nativeEntry) validate(b nativeBackend) (nativeCredential, error) {
	if v.Version != 3 || !bundleIDPattern.MatchString(v.ID) || len(v.ID) > 128 || v.CreatedAt.IsZero() ||
		(v.Kind != "agy" && v.Kind != "claude") || (v.Kind == "agy" && v.Email == "") || strings.TrimSpace(v.Email) != v.Email {
		return nativeCredential{}, errNativeAccount
	}
	if !v.DeletedAt.IsZero() {
		if v.Value != "" || v.Label != "" || !v.LabelAt.IsZero() || !v.CredentialAt.IsZero() || v.DeletedAt.Before(v.CreatedAt) {
			return nativeCredential{}, errNativeAccount
		}
		return nativeCredential{}, nil
	}
	if strings.TrimSpace(v.Label) == "" || strings.ContainsAny(v.Label, "\x00\r\n") || v.CredentialAt.IsZero() || v.LabelAt.IsZero() {
		return nativeCredential{}, errNativeAccount
	}
	value, expiry, refresh, err := b.parse(v.Value, v.Email, v.Label)
	if err != nil || value != v.Value {
		return nativeCredential{}, errNativeAccount
	}
	return nativeCredential{value, expiry, refresh}, nil
}

func (r Runner) enqueueNativeAccounts(ctx context.Context, passphrase string) error {
	s, ok := r.Secrets.(nativeSecrets)
	if !ok {
		return nil
	}
	for _, kind := range []string{"agy", "claude"} {
		rows, err := r.Store.NativeAccounts(ctx, kind)
		if err != nil {
			return err
		}
		b := backendFor(kind, s)
		for _, row := range rows {
			if row.Pending {
				continue
			}
			v := nativeEntry{Version: 3, Kind: kind, ID: row.ID, Email: strings.ToLower(row.Email), CreatedAt: row.CreatedAt}
			expired := false
			switch row.Status {
			case "deleted":
				v.DeletedAt = row.UpdatedAt
			case b.status:
				if !row.Configured {
					r.Native.renewals.warn(v)
					continue
				}
				c, err := b.credential(row)
				if err != nil {
					r.Native.renewals.warn(v)
					continue
				}
				expired = !c.expiry.After(time.Now())
				if expired && kind != "agy" {
					continue
				}
				v.Label, v.LabelAt, v.CredentialAt, v.Value = row.Label, row.LabelAt, row.CredentialAt, c.value
				if kind == "claude" && v.Email == "" {
					if err := r.Store.RememberClaudeIdentity(ctx, c.anonymousKey(passphrase), v.ID); err != nil {
						return err
					}
				}
			default:
				continue
			}
			if _, err := v.validate(b); err != nil {
				r.Native.renewals.warn(v)
				continue
			}
			plain, err := json.Marshal(v)
			if err != nil {
				return errNativeAccount
			}
			key := secretBundleKey(plain, v.objectID(), passphrase)
			applied, err := r.Store.SyncWasApplied(ctx, key)
			if err != nil {
				return err
			}
			if applied {
				continue
			}
			if expired {
				if q := r.Native.renewals; q != nil && !q.ready {
					q.local = append(q.local, v)
				}
				continue
			}
			obj, err := encryptSecretBundle(v, v.objectID(), passphrase)
			if err := r.enqueueSecretBundle(ctx, obj, err); err != nil {
				return err
			}
		}
	}
	return nil
}

// Resolve ID and independent imports together. A refresh token already owned
// by a different row is a conflict even on an update with an exact ID match.
func matchNative(rows []store.NativeAccount, b nativeBackend, v nativeEntry, in nativeCredential, id, known string) (*store.NativeAccount, nativeCredential, error) {
	var match *store.NativeAccount
	var previous nativeCredential
	for i := range rows {
		row := &rows[i]
		sameID := row.ID == id
		sameEmail := v.Email != "" && strings.EqualFold(row.Email, v.Email)
		if row.Status == "deleted" {
			if sameID || ((sameEmail || row.ID == known) && !v.CreatedAt.After(row.UpdatedAt)) {
				return row, previous, nil
			}
			continue
		}
		var current nativeCredential
		var err error
		if row.Configured {
			current, err = b.credential(*row)
		}
		sameRefresh := row.ID == known || (in.refresh != "" && in.refresh == current.refresh)
		if !sameID && !sameEmail && !sameRefresh {
			continue
		}
		// Do not infer an identity change from a new credential. For accounts
		// without email, only a stable ID or the same refresh token links rows.
		if err != nil || row.Pending || match != nil || !strings.EqualFold(v.Email, row.Email) || (id != v.ID && !sameID) {
			return nil, previous, errNativeAccount
		}
		match, previous = row, current
	}
	return match, previous, nil
}

func applyNative(ctx context.Context, db *store.Store, secrets SecretReaderWriter, managers NativeManagers, obj domain.SyncObject, v nativeEntry, passphrase string) error {
	s, ok := secrets.(nativeSecrets)
	if !ok || v.objectID() != obj.ID {
		return errNativeAccount
	}
	b := backendFor(v.Kind, s)
	in, err := v.validate(b)
	if err != nil {
		return err
	}
	id, err := db.NativeAlias(ctx, v.Kind, v.ID)
	if err != nil || id == "" {
		return err
	}
	rows, err := db.NativeAccounts(ctx, v.Kind)
	if err != nil {
		return err
	}
	if !v.DeletedAt.IsZero() {
		return deleteNative(ctx, db, managers, b, v, id, rows)
	}
	expired := !in.expiry.After(time.Now())
	if expired && v.Kind != "agy" {
		return nil
	}
	var anonymousKey, known string
	if v.Kind == "claude" && v.Email == "" {
		anonymousKey = in.anonymousKey(passphrase)
		known, err = db.NativeAlias(ctx, v.Kind, anonymousKey)
		if err != nil {
			return err
		}
		if known == anonymousKey {
			known = ""
		}
	}
	local, previous, err := matchNative(rows, b, v, in, id, known)
	if err != nil {
		return err
	}
	if local != nil {
		if local.Status == "deleted" {
			if local.ID == id || v.ID != id {
				return nil
			}
			return db.SaveNativeSync(ctx, v.Kind, v.ID, "", nil, nil)
		}
		id = local.ID
	}
	if expired {
		// A stale snapshot must not acquire a new lifetime and outrank a
		// newer login. A locally queued renewal must still match exactly.
		localExport := len(obj.Payload) == 0 && managers.renewals != nil && managers.renewals.ready
		if localExport {
			if local == nil || id != v.ID || previous.value != in.value || !local.CredentialAt.Equal(v.CredentialAt) || !local.LabelAt.Equal(v.LabelAt) {
				return nil
			}
		} else if local != nil && local.Configured && !newerNative(v, in, local, previous) {
			return nil
		}
		if local != nil && local.ID == v.ID && !local.CreatedAt.Equal(v.CreatedAt) {
			return errNativeAccount
		}
		if managers.renewals == nil || !managers.renewals.ready {
			return errAgyRenewal
		}
	}
	unlock, err := managers.lock(ctx, v.Kind, id, v.Email)
	if err != nil {
		return errNativeStorage
	}
	defer unlock()
	// The lookup preceded the Turn lock. Recheck after acquiring it so an
	// intervening refresh or an independent import cannot be overwritten.
	recheck := func(candidate nativeCredential) error {
		rows, err := db.NativeAccounts(ctx, v.Kind)
		if err != nil {
			return err
		}
		checked, current, err := matchNative(rows, b, v, candidate, id, known)
		if err != nil || (checked == nil) != (local == nil) || (checked != nil && *checked != *local) || current.value != previous.value {
			return errNativeStorage
		}
		return nil
	}
	if err := recheck(in); err != nil {
		return err
	}
	if expired {
		in, err = managers.renewals.refresh(ctx, managers.Agy, obj, v, in)
		if err != nil {
			return err
		}
		// Rotation can change the refresh identity. Recheck both ownership
		// and the saved snapshot after the potentially slow CLI round trip.
		if err := recheck(in); err != nil {
			return err
		}
	}
	if err := saveNative(ctx, db, b, v, id, local, previous, in); err != nil {
		return err
	}
	if expired {
		managers.renewals.changed = true
	}
	if anonymousKey != "" {
		return db.RememberClaudeIdentity(ctx, anonymousKey, id)
	}
	return nil
}

func newerNative(v nativeEntry, in nativeCredential, local *store.NativeAccount, previous nativeCredential) bool {
	return !in.expiry.Before(previous.expiry) && !v.CredentialAt.Before(local.CredentialAt) &&
		(in.expiry.After(previous.expiry) || v.CredentialAt.After(local.CredentialAt))
}

// Stage a replacement in the private store, commit the new reference and
// identity together, then retire the prior secret. Keep local runtime fields.
func saveNative(ctx context.Context, db *store.Store, b nativeBackend, v nativeEntry, id string, local *store.NativeAccount, previous, in nativeCredential) error {
	next := store.NativeAccount{Kind: v.Kind, ID: id, Email: strings.ToLower(v.Email), CreatedAt: v.CreatedAt}
	if local != nil {
		next = *local
	}
	// A late historical token may even have a longer lifetime. Both clocks
	// must agree before replacing a working credential.
	rotate := local == nil || !local.Configured || newerNative(v, in, local, previous)
	if previous.refresh != "" && in.refresh == "" {
		return errNativeAccount
	}
	if rotate {
		next.CredentialAt = v.CredentialAt
		next.Status = b.status
	}
	if local == nil || v.LabelAt.After(next.LabelAt) {
		next.Label, next.LabelAt = v.Label, v.LabelAt
	}
	if local != nil && next == *local && (!rotate || in.value == previous.value) {
		if id == v.ID {
			return nil
		}
		return db.SaveNativeSync(ctx, v.Kind, v.ID, id, nil, nil)
	}
	next.UpdatedAt = next.CredentialAt
	if next.LabelAt.After(next.UpdatedAt) {
		next.UpdatedAt = next.LabelAt
	}
	if local != nil && local.UpdatedAt.After(next.UpdatedAt) {
		next.UpdatedAt = local.UpdatedAt
	}
	write := rotate && in.value != previous.value
	if write {
		next.CredentialRef = v.Kind + "-account/" + id + "/" + domain.NewID(b.refKind)
		if err := b.put(next.CredentialRef, in.value); err != nil {
			return errNativeStorage
		}
	}
	if err := db.SaveNativeSync(ctx, v.Kind, v.ID, id, local, &next); err != nil {
		if write {
			_ = b.remove(next.CredentialRef)
		}
		return errNativeStorage
	}
	if write && local != nil {
		if validNativeRef(*local) {
			_ = b.remove(local.CredentialRef)
		}
		if v.Kind == "agy" {
			_, _ = db.ClearModelCooldownsForAgyAccount(ctx, id)
		} else {
			_, _ = db.ClearModelCooldownsForClaudeAccount(ctx, id)
		}
	}
	return nil
}

// A delete targets the exact generation or an already established alias.
// Never delete a later login just because it reused the email.
func deleteNative(ctx context.Context, db *store.Store, managers NativeManagers, b nativeBackend, v nativeEntry, id string, rows []store.NativeAccount) error {
	for _, row := range rows {
		if row.ID != id {
			continue
		}
		if row.Status == "deleted" {
			return nil
		}
		if !strings.EqualFold(row.Email, v.Email) || !validNativeRef(row) || row.CreatedAt.After(v.DeletedAt) || (id == v.ID && !v.CreatedAt.Equal(row.CreatedAt)) {
			return errNativeAccount
		}
		unlock, err := managers.lock(ctx, v.Kind, id, row.Email)
		if err != nil {
			return errNativeStorage
		}
		defer unlock()
		if v.Kind == "agy" {
			item, err := db.MarkAgyAccountForDeletion(ctx, id)
			if err != nil || b.remove(item.CredentialRef) != nil {
				return errNativeStorage
			}
			return db.FinishAgyAccountDeletionAt(ctx, id, v.DeletedAt)
		}
		item, err := db.MarkClaudeAccountForDeletion(ctx, id)
		if err != nil || b.remove(item.CredentialRef) != nil {
			return errNativeStorage
		}
		return db.FinishClaudeAccountDeletionAt(ctx, id, v.DeletedAt)
	}
	return db.SaveNativeSync(ctx, v.Kind, v.ID, "", nil, nil)
}

// Old readers and devices without the passphrase quarantine opaque events
// while advancing the cursor. Retry those snapshots when the reader is ready.
func (r Runner) retryNativeAccounts(ctx context.Context, engine *Engine) error {
	conflicts, err := r.Store.SyncConflicts(ctx, r.scope())
	if err != nil {
		return err
	}
	for _, c := range conflicts {
		if c.ObjectType != TypeSecretBundle || !strings.HasPrefix(c.ObjectID, nativePrefix) {
			continue
		}
		obj := domain.SyncObject{Type: c.ObjectType, ID: c.ObjectID, Operation: "upsert", Payload: c.RemotePayload, RemoteVersion: c.RemoteVersion}
		if err := engine.Apply(ctx, obj); err != nil {
			continue
		}
		if _, err := r.Store.ResolveSyncConflictsForObject(ctx, r.scope(), obj.Type, obj.ID, time.Now().UTC()); err != nil {
			return err
		}
	}
	return nil
}
