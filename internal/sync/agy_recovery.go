package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	recoveryPages = 64
	recoverySteps = 12
	recoveryRetry = "旧版账号补查中断，下次同步重试。"
)

// A 0.5.721 reader recorded even expired bundles as successfully consumed.
// Limit the one-time search to those receipts, excluding known tombstones,
// Claude accounts and usable local credentials an expired grant cannot beat.
func (r Runner) recoveryExclusions(ctx context.Context) (map[string]bool, error) {
	exclude := map[string]bool{}
	s, ok := r.Secrets.(nativeSecrets)
	for _, kind := range []string{"agy", "claude"} {
		rows, err := r.Store.NativeAccounts(ctx, kind)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			v := nativeEntry{Kind: kind, ID: row.ID}
			skip := kind == "claude" || row.Status == "deleted"
			if !skip && ok && row.Configured {
				c, err := backendFor(kind, s).credential(row)
				skip = err == nil && c.expiry.After(time.Now())
			}
			if skip {
				exclude[v.objectID()] = true
			}
			v.DeletedAt = time.Unix(1, 0)
			exclude[v.objectID()] = true
		}
	}
	return exclude, nil
}

func (r Runner) recoverSkippedAgy(parent context.Context, client *Client, settings domain.SyncSettings, boundary string, watermark int64, phrase string) string {
	// Leave time to publish the normal result even when the last request stalls.
	deadline := time.Now().Add(40 * time.Second)
	if end, ok := parent.Deadline(); ok && end.Add(-250*time.Millisecond).Before(deadline) {
		deadline = end.Add(-250 * time.Millisecond)
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	p, err := r.Store.AgyRecovery(ctx, settings)
	if errors.Is(err, sql.ErrNoRows) {
		if boundary == "" {
			boundary = "0"
		}
		upper, e := strconv.ParseInt(boundary, 10, 64)
		if e != nil || upper < 0 {
			return recoveryRetry
		}
		exclude, e := r.recoveryExclusions(ctx)
		if e != nil {
			return recoveryRetry
		}
		p, err = r.Store.StartAgyRecovery(ctx, settings, upper, watermark, exclude)
	}
	if err != nil {
		return recoveryRetry
	}
	pending, _, err := r.Store.AgyRecoveryRemaining(ctx, p.ID)
	if err != nil {
		return recoveryRetry
	}
	if !pending {
		return ""
	}
	if p.After < p.Through {
		start := p.After
		scanEnd := time.Now().Add(5 * time.Second)
		if reserve := deadline.Add(-100 * time.Millisecond); reserve.Before(scanEnd) {
			scanEnd = reserve
		}
		scan, stop := context.WithDeadline(ctx, scanEnd)
		p, err = r.scanAgyHistory(scan, client, settings, p)
		timedOut := errors.Is(scan.Err(), context.DeadlineExceeded)
		stop()
		// If even the first page is too slow, retry the same position
		// with a smaller request. A timeout never certifies a page.
		if timedOut && p.After == start && p.PageSize > 1 && ctx.Err() == nil {
			if _, saveErr := r.Store.SaveAgyPage(ctx, p, p.After, p.PageSize/2, nil); saveErr != nil {
				return recoveryRetry
			}
		}
		if err != nil || p.After < p.Through {
			reason := "已达到本轮上限"
			if err != nil {
				reason = "暂时中断"
			}
			if p.After == 0 {
				return "旧版账号补查" + reason + "，尚无已完成的页，下次同步从头重试。"
			}
			return fmt.Sprintf("旧版账号补查%s，下次同步从已保存的位置 %d/%d 继续。", reason, p.After, p.Through)
		}
	}
	r.report("recovering", "正常同步已完成，正在核对旧版账号包", 0)
	return r.restoreAgyHistory(ctx, settings, p, phrase)
}

// Old centers ignore native_until and return ordinary ordered pages. Never
// assume a sequence is a row count: gaps can carry even a short page past the
// fence. Subdivide such pages until the in-range prefix is unambiguous.
func (r Runner) scanAgyHistory(ctx context.Context, client *Client, settings domain.SyncSettings, p store.AgyRecovery) (store.AgyRecovery, error) {
	upper := strconv.FormatInt(p.Through, 10)
	for page := 0; page < recoveryPages && p.After < p.Through; page++ {
		if err := ctx.Err(); err != nil {
			return p, err
		}
		r.report("recovering", fmt.Sprintf("正常同步已完成，补查旧版账号历史 %d/%d", p.After, p.Through), 0)
		size := int(min(int64(p.PageSize), p.Through-p.After))
		response, err := client.pull(ctx, settings.Scope, strconv.FormatInt(p.After, 10), settings.DeviceID, size, upper)
		if err != nil {
			// The existing decoder limits each response to 8 MiB.
			if size > 1 && errors.Is(err, io.ErrUnexpectedEOF) {
				p, err = r.Store.SaveAgyPage(ctx, p, p.After, size/2, nil)
				if err == nil {
					continue
				}
			}
			return p, err
		}
		next, err := strconv.ParseInt(response.Cursor, 10, 64)
		filtered := response.NativeUntil == upper
		empty := len(response.Objects) == 0
		if err != nil || next < p.After || len(response.Objects) > size ||
			response.NativeUntil != "" && !filtered || filtered && next > p.Through ||
			empty && (response.HasMore || next != p.After) || !empty && next == p.After {
			return p, errors.New("invalid recovery cursor")
		}
		var matches []domain.SyncObject
		nextSize := min(100, p.PageSize*2)
		switch {
		case next > p.Through && len(response.Objects) > 1:
			next, nextSize = p.After, len(response.Objects)/2
		case next > p.Through:
			next = p.Through
		default:
			for _, obj := range response.Objects {
				if obj.Type == TypeSecretBundle && strings.HasPrefix(obj.ID, nativePrefix) && obj.Operation == "upsert" && !isAgyClaim(obj) && len(obj.Payload) > 0 && obj.Payload[0] == '"' {
					matches = append(matches, obj)
				}
			}
			if !response.HasMore {
				next = p.Through
			}
		}
		p, err = r.Store.SaveAgyPage(ctx, p, next, nextSize, matches)
		if err != nil {
			return p, err
		}
	}
	return p, nil
}

var errRecoveryBundle = errors.New("unreadable recovery bundle")

func readRecoveryEntry(obj domain.SyncObject, phrase string) (nativeEntry, error) {
	var v nativeEntry
	plain, err := openBundle(obj.Payload, phrase)
	if err != nil || secretBundleKey(plain, obj.ID, phrase) != obj.IdempotencyKey {
		return v, errRecoveryBundle
	}
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()
	if !json.Valid(plain) || decoder.Decode(&v) != nil || v.objectID() != obj.ID || v.Version != 3 {
		return v, errNativeAccount
	}
	return v, nil
}

// Reduce a long series of updates in bounded steps. Keep the newest grant,
// even when an older snapshot arrived last, and claim the last center version.
// Do not put partially scanned history in the ordinary conflict retry queue.
func (r Runner) restoreAgyBatch(ctx context.Context, p store.AgyRecovery, objects []domain.SyncObject, phrase string) error {
	obj := objects[0]
	v, err := readRecoveryEntry(obj, phrase)
	if err != nil {
		return err
	}
	if v.Kind == "claude" || !v.DeletedAt.IsZero() {
		return r.Store.FinishAgyCandidate(ctx, p.ID, obj, 0)
	}
	if v.Kind != "agy" {
		return errNativeAccount
	}
	b := nativeBackend{parse: agyaccount.PortableCredential}
	in, err := v.validate(b)
	if err != nil {
		return errNativeAccount
	}
	if len(objects) > 1 {
		other := objects[1]
		newer, err := readRecoveryEntry(other, phrase)
		if err != nil {
			return err
		}
		if !v.CreatedAt.Equal(newer.CreatedAt) || !strings.EqualFold(v.Email, newer.Email) {
			return errNativeAccount
		}
		if _, err = newer.validate(b); err != nil {
			return errNativeAccount
		}
		if v.CredentialAt.After(newer.CredentialAt) || v.CredentialAt.Equal(newer.CredentialAt) && laterAgyExpiry(v, newer) {
			return r.Store.MergeAgyCandidates(ctx, p.ID, obj, other)
		}
		return r.Store.MergeAgyCandidates(ctx, p.ID, other, obj)
	}
	if !in.expiry.After(time.Now()) {
		// Delete envelopes have a different object ID. A quarantined delete
		// must block a grant even if its secret cannot yet be opened.
		tombstone := v
		tombstone.DeletedAt = time.Unix(1, 0)
		deleted, err := r.Store.HasNativeReceipt(ctx, r.scope(), tombstone.objectID())
		if err != nil {
			return err
		}
		if deleted {
			return r.Store.FinishAgyCandidate(ctx, p.ID, obj, 0)
		}
		conflicts, err := r.Store.SyncConflicts(ctx, r.scope())
		if err != nil {
			return err
		}
		for _, c := range conflicts {
			if c.ObjectType == TypeSecretBundle && (c.ObjectID == obj.ID || c.ObjectID == tombstone.objectID()) {
				return errAgyRenewal
			}
		}
		if err = applyNative(ctx, r.Store, r.Secrets, r.Native, obj, v, phrase); err != nil {
			return err
		}
	}
	return r.Store.FinishAgyCandidate(ctx, p.ID, obj, 0)
}

func (r Runner) recoverySettingsMatch(ctx context.Context, settings domain.SyncSettings, phrase string) bool {
	current, err := r.Store.SyncSettings(ctx, settings.Scope)
	ref := r.PassphraseRef
	if ref == "" {
		ref = DefaultPassphraseRef
	}
	saved, ok := r.Secrets.Get(ref)
	return err == nil && ok && saved == phrase && current.Endpoint == settings.Endpoint && current.DeviceID == settings.DeviceID
}

// A delete travels under its own object ID, so the version check on the
// renewal claim alone cannot detect it. Check the uncommitted tail before
// and after the CLI call. Only normal Pull may apply it or move its cursor.
func (r Runner) recoveryGuard(settings domain.SyncSettings, phrase string) func(context.Context, nativeEntry) error {
	return func(ctx context.Context, v nativeEntry) error {
		if !r.recoverySettingsMatch(ctx, settings, phrase) {
			return errAgyRenewal
		}
		state, err := r.Store.SyncState(ctx, settings.Scope)
		if err != nil || state.Cursor == "" {
			return errAgyRenewal
		}
		page, err := r.Native.renewals.engine.Remote.Pull(ctx, settings.Scope, state.Cursor, settings.DeviceID, 100)
		if err != nil || page.HasMore {
			return errAgyRenewal
		}
		id := v.objectID()
		v.DeletedAt = time.Unix(1, 0)
		tombstone := v.objectID()
		for _, item := range page.Objects {
			if item.Type == TypeSecretBundle && !isAgyClaim(item) && (item.ID == id || item.ID == tombstone) {
				return errAgyRenewal
			}
		}
		return nil
	}
}

func (r Runner) restoreAgyHistory(ctx context.Context, settings domain.SyncSettings, p store.AgyRecovery, phrase string) string {
	started := time.Now().UnixNano()
	q := r.Native.renewals
	q.changed = false
	q.checkRecovery = r.recoveryGuard(settings, phrase)
	defer func() { q.checkRecovery = nil }()
	failed := false
	for step := 0; step < recoverySteps; step++ {
		objects, err := r.Store.AgyRecoveryBatch(ctx, p.ID, started)
		if err != nil {
			return recoveryRetry
		}
		if len(objects) == 0 {
			break
		}
		if !r.recoverySettingsMatch(ctx, settings, phrase) {
			return recoveryRetry
		}
		if err = r.restoreAgyBatch(ctx, p, objects, phrase); err != nil {
			if errors.Is(err, errRecoveryBundle) {
				q.checkPhrase = true
			}
			failed = true
			if r.Store.FinishAgyCandidate(ctx, p.ID, objects[0], started) != nil {
				return recoveryRetry
			}
		}
	}
	if q.changed {
		r.report("recovering", "正在上传补查后的续期结果", 0)
		upload := *q.engine
		upload.Report = nil
		if !r.recoverySettingsMatch(ctx, settings, phrase) || r.enqueueNativeAccounts(ctx, phrase) != nil || r.drainPending(ctx, &upload) != nil {
			return "旧版账号已补齐，续期结果尚未确认上传，下次同步重试。"
		}
	}
	pending, missing, err := r.Store.AgyRecoveryRemaining(ctx, p.ID)
	if err != nil {
		return recoveryRetry
	}
	if missing {
		return "旧版账号补查未找到部分历史包，请在来源设备重新授权并同步。"
	}
	if failed {
		return "部分旧版账号补查未完成，下次同步会用已保存的加密包重试。若持续失败，请在来源设备重新授权。"
	}
	if pending {
		return "旧版账号补查已保存进度，下次同步继续核对加密包。"
	}
	return "旧版账号补查完成。"
}
