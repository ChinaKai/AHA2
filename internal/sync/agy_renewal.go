package sync

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

var errAgyRenewal = errors.New("AGY 账号需要续期，请重试同步或重新授权")

// RunOnce first consumes the full backlog, including tombstones. Only then
// may an unsent local snapshot or a still-missing remote grant be renewed.
type agyRenewals struct {
	engine         *Engine
	local          []nativeEntry
	ready, changed bool
	warning        bool
	checkPhrase    bool
	checkRecovery  func(context.Context, nativeEntry) error
}

func (q *agyRenewals) warn(v nativeEntry) {
	if q == nil || v.Kind != "agy" || !v.DeletedAt.IsZero() {
		return
	}
	q.warning = true
}

func (q *agyRenewals) detail() string {
	if q == nil {
		return ""
	}
	var messages []string
	if q.checkPhrase {
		messages = append(messages, "部分旧版账号包无法解密，请核对同步口令后重试。")
	}
	if q.warning {
		messages = append(messages, "部分 AGY 账号未同步。请重试同步，仍失败请在来源设备重新授权。")
	}
	return strings.Join(messages, "")
}

// A delayed delivery can reach several new devices at once. Use the center's
// existing optimistic write for this exact version. Reuse the opaque v3
// envelope: older readers see an ordinary expired duplicate. The center
// deduplicates by (device, key), so a lost ACK or retry belongs to the same
// winner. A claim is never itself a candidate for another claim.
const agyClaim = "native-renewal-v1"

func isAgyClaim(obj domain.SyncObject) bool {
	return obj.Type == TypeSecretBundle && strings.HasPrefix(obj.ID, nativePrefix) &&
		obj.Operation == "upsert" && obj.SourceVersion == agyClaim
}

// The conflict table has one slot per object. Keep the newer grant when
// expired updates arrive in reverse order, but use the latest center version
// for the conditional write. Never turn an older grant into a fresh login.
func (q *agyRenewals) stage(ctx context.Context, db *store.Store, obj domain.SyncObject, v nativeEntry, passphrase string) error {
	conflicts, err := db.SyncConflicts(ctx, q.engine.Scope)
	if err != nil {
		return err
	}
	for _, c := range conflicts {
		if c.ObjectType != TypeSecretBundle || c.ObjectID != obj.ID {
			continue
		}
		oldVersion, _ := strconv.ParseUint(c.RemoteVersion, 10, 64)
		version, _ := strconv.ParseUint(obj.RemoteVersion, 10, 64)
		if oldVersion >= version && oldVersion != 0 {
			return nil
		}
		plain, err := openBundle(c.RemotePayload, passphrase)
		var old nativeEntry
		if err != nil || json.Unmarshal(plain, &old) != nil || old.objectID() != obj.ID || !old.CreatedAt.Equal(v.CreatedAt) || !strings.EqualFold(old.Email, v.Email) {
			break
		}
		if old.CredentialAt.After(v.CredentialAt) || old.CredentialAt.Equal(v.CredentialAt) && laterAgyExpiry(old, v) {
			obj.Payload = c.RemotePayload
		}
		break
	}
	return db.AddSyncConflict(ctx, domain.SyncConflict{Scope: q.engine.Scope, ObjectType: obj.Type, ObjectID: obj.ID, RemotePayload: obj.Payload, RemoteVersion: obj.RemoteVersion})
}

func laterAgyExpiry(a, b nativeEntry) bool {
	_, first, _, err := agyaccount.PortableCredential(a.Value, a.Email, a.Label)
	_, second, _, _ := agyaccount.PortableCredential(b.Value, b.Email, b.Label)
	return err == nil && first.After(second)
}

func (q *agyRenewals) claim(ctx context.Context, obj domain.SyncObject) error {
	if version, err := strconv.ParseUint(obj.RemoteVersion, 10, 64); err != nil || version == 0 {
		return errAgyRenewal
	}
	e := q.engine
	// Only public routing fields belong in this device-scoped retry key.
	key := agyClaim + ":" + obj.ID + ":" + obj.RemoteVersion
	claim := domain.SyncObject{Type: TypeSecretBundle, ID: obj.ID, Operation: "upsert", Payload: obj.Payload,
		BaseVersion: obj.RemoteVersion, SourceVersion: agyClaim, IdempotencyKey: key}
	response, err := e.Remote.Push(ctx, PushRequest{Scope: e.Scope, DeviceID: e.DeviceID, Objects: []domain.SyncObject{claim}})
	if err != nil || len(response.AckedKeys) != 1 || response.AckedKeys[0] != key || len(response.Conflicts) != 0 {
		return errAgyRenewal
	}
	return nil
}

func (q *agyRenewals) refresh(ctx context.Context, manager *agyaccount.Manager, obj domain.SyncObject, v nativeEntry, in nativeCredential) (nativeCredential, error) {
	if !manager.CanRefreshForSync() {
		return nativeCredential{}, errAgyRenewal
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if len(obj.Payload) > 0 {
		if err := q.claim(ctx, obj); err != nil {
			return nativeCredential{}, err
		}
	}
	if q.checkRecovery != nil && q.checkRecovery(ctx, v) != nil {
		return nativeCredential{}, errAgyRenewal
	}
	raw, err := manager.RefreshForSync(ctx, v.Email, in.refresh)
	if err != nil || q.checkRecovery != nil && q.checkRecovery(ctx, v) != nil {
		return nativeCredential{}, errAgyRenewal
	}
	value, expiry, refresh, err := agyaccount.PortableCredential(raw, v.Email, v.Label)
	if err != nil || !expiry.After(time.Now()) {
		return nativeCredential{}, errAgyRenewal
	}
	// Keep the grant's original CredentialAt. Renewing an old access token
	// must not make a historical grant look like a more recent login.
	return nativeCredential{value, expiry, refresh}, nil
}

func (r Runner) finishAgyRenewals(ctx context.Context, passphrase string) error {
	q := r.Native.renewals
	q.ready = true
	if err := r.retryNativeAccounts(ctx, q.engine); err != nil {
		return err
	}
	for _, v := range q.local {
		plain, _ := json.Marshal(v)
		key := secretBundleKey(plain, v.objectID(), passphrase)
		known, err := r.Store.SyncAppliedOrQueuedKeys(ctx, []string{key})
		if err != nil {
			return err
		}
		if len(known) > 0 {
			continue
		}
		if err := applyNative(ctx, r.Store, r.Secrets, r.Native, domain.SyncObject{ID: v.objectID()}, v, passphrase); err != nil {
			q.warn(v)
		}
	}
	if !q.changed {
		return ctx.Err()
	}
	// A rotation must reach the original sender too, even if this device
	// will be offline by the next scheduled sync.
	if err := r.enqueueNativeAccounts(ctx, passphrase); err != nil {
		return err
	}
	return r.drainPending(ctx, q.engine)
}
