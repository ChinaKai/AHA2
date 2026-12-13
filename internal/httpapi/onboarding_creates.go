package httpapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/store"
)

// A create the setup guide sends carries onboarding_operation_id. Retries of
// one operation (a lost response, a reload, another tab taking the walk over)
// make one object: the first create binds its object to the operation in the
// transaction that inserts it, and later attempts with the same content get
// that object back. A retry with different content is refused with the object
// the operation already made, so a changed input is never reported as saved.
// Creates without the id, the ordinary forms, behave as before, so two
// separate creates with the same name still make two objects.

var onboardingOperationPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)

const onboardingCreateWait = 10 * time.Second

// onboardingPasswordNotSaved answers a replayed workspace create that sent an
// SSH password: the workspace exists, this request's password was not stored.
const onboardingPasswordNotSaved = "已创建工作区，本次输入的密码未保存，如需更改请在工作区编辑"

type onboardingCreateLocks struct {
	mu   sync.Mutex
	held map[string]chan struct{}
	// wait bounds how long a retry waits for the attempt in progress; zero
	// uses onboardingCreateWait. hook, set by tests, runs at "arrived" (before
	// waiting) and "reserved" (holding the operation, before creating).
	wait time.Duration
	hook func(stage string, claim store.OnboardingCreate)
}

func (l *onboardingCreateLocks) lock(ctx context.Context, key string) (func(), bool) {
	wait := l.wait
	if wait <= 0 {
		wait = onboardingCreateWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		l.mu.Lock()
		busy, ok := l.held[key]
		if !ok {
			if l.held == nil {
				l.held = map[string]chan struct{}{}
			}
			done := make(chan struct{})
			l.held[key] = done
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				delete(l.held, key)
				l.mu.Unlock()
				close(done)
			}, true
		}
		l.mu.Unlock()
		select {
		case <-busy:
		case <-timer.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

func (l *onboardingCreateLocks) at(stage string, claim store.OnboardingCreate) {
	if l.hook != nil {
		l.hook(stage, claim)
	}
}

// onboardingCreate is one guide create in progress, holding its operation.
type onboardingCreate struct {
	server *Server
	claim  store.OnboardingCreate
	unlock func()
}

func onboardingFingerprint(kind, scope string, fields ...any) string {
	encoded, _ := json.Marshal(append([]any{kind, scope}, fields...))
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// beginOnboardingCreate takes the operation operationID names. It returns
// (nil, false) for an ordinary create, (op, false) when the caller should
// create and bind the object, and (op, true) when the response was written:
// a refused id, an attempt still in progress, a retry with other content, or
// the operation's existing object (replay writes it, with the lock held so a
// Task's first start happens once, and reports false when the object has
// since been deleted: the operation then creates again). Callers call
// op.done when finished.
func (s *Server) beginOnboardingCreate(writer http.ResponseWriter, request *http.Request, operationID, kind, scope, fingerprint string, replay func(objectID string) bool) (*onboardingCreate, bool) {
	if operationID == "" {
		return nil, false
	}
	session, ok := sessionFromContext(request.Context())
	if !ok || session.OwnerID == "" {
		return nil, false
	}
	if !onboardingOperationPattern.MatchString(operationID) {
		writeError(writer, http.StatusBadRequest, "invalid_onboarding_operation")
		return nil, true
	}
	claim := store.OnboardingCreate{
		OwnerID: session.OwnerID, OperationID: operationID, Kind: kind, Scope: scope, Fingerprint: fingerprint,
	}
	locks := &s.onboardingCreates
	locks.at("arrived", claim)
	unlock, ok := locks.lock(request.Context(), session.OwnerID+"\x00"+operationID)
	if !ok {
		writeOnboardingInProgress(writer)
		return nil, true
	}
	op := &onboardingCreate{server: s, unlock: unlock, claim: claim}
	existing, reserved, err := s.store.ReserveOnboardingCreate(request.Context(), op.claim)
	if err != nil {
		op.done()
		writeError(writer, http.StatusInternalServerError, "onboarding_operation_failed")
		return nil, true
	}
	if !reserved {
		// An operation belongs to one owner (the key), one kind and one
		// target: never another, also after its object was deleted.
		if existing.Kind != kind || existing.Scope != scope {
			op.done()
			writeJSON(writer, http.StatusConflict, map[string]any{
				"ok": false, "error": "onboarding_operation_conflict",
				"message": "这次引导操作属于原来的目标，不能改到别的项目或工作区；新填写的内容没有保存",
				"kind":    existing.Kind, "object_id": existing.ObjectID,
			})
			return nil, true
		}
		switch {
		case existing.ObjectID != "" && existing.Fingerprint == fingerprint:
			if replay(existing.ObjectID) {
				op.done()
				return nil, true
			}
			if !s.reopenOnboardingCreate(writer, request, op, existing.ObjectID) {
				return nil, true
			}
		case existing.ObjectID != "":
			// Other content for the same target. While the operation's
			// object exists the change is refused; when it is gone (deleted
			// since), the operation creates again with the new content. Only
			// a lookup that found no such object counts as gone: a failed
			// read leaves the result unknown.
			gone, err := s.onboardingObjectMissing(request.Context(), existing.Kind, existing.ObjectID)
			if err != nil {
				op.done()
				writeOnboardingUnsettled(writer, kind, "")
				return nil, true
			}
			if !gone {
				op.done()
				writeJSON(writer, http.StatusConflict, map[string]any{
					"ok": false, "error": "onboarding_operation_conflict",
					"message": "这次引导创建已经保存过，新填写的内容没有保存",
					"kind":    existing.Kind, "object_id": existing.ObjectID,
				})
				return nil, true
			}
			if !s.reopenOnboardingCreate(writer, request, op, existing.ObjectID) {
				return nil, true
			}
		default:
			// An earlier attempt made nothing; this one replaces its content.
			retargeted, err := s.store.RetargetOnboardingCreate(request.Context(), op.claim)
			if err != nil {
				op.done()
				writeError(writer, http.StatusInternalServerError, "onboarding_operation_failed")
				return nil, true
			}
			if !retargeted {
				op.done()
				writeOnboardingInProgress(writer)
				return nil, true
			}
		}
	}
	locks.at("reserved", claim)
	return op, false
}

// reopenOnboardingCreate frees the operation of its deleted object for this
// attempt. Another process on the same database may have reopened or rebound
// it first: then the outcome is that attempt's, still in progress.
func (s *Server) reopenOnboardingCreate(writer http.ResponseWriter, request *http.Request, op *onboardingCreate, goneObjectID string) bool {
	reopened, err := s.store.ReopenOnboardingCreate(request.Context(), op.claim, goneObjectID)
	if err != nil {
		op.done()
		writeError(writer, http.StatusInternalServerError, "onboarding_operation_failed")
		return false
	}
	if !reopened {
		op.done()
		writeOnboardingInProgress(writer)
		return false
	}
	return true
}

func writeOnboardingInProgress(writer http.ResponseWriter) {
	writeErrorDetail(writer, http.StatusConflict, "onboarding_operation_in_progress", "上一次保存仍在处理，结果还不确定，请稍后重新读取")
}

// context makes the store bind the created object to the operation.
func (op *onboardingCreate) context(ctx context.Context) context.Context {
	if op == nil {
		return ctx
	}
	return store.WithOnboardingClaim(ctx, op.claim)
}

// failed looks at a failed create: landed means it still made its object
// (kept, so a retry gets it back), known false means the outcome could not be
// read. Otherwise the operation is freed for a corrected retry.
func (op *onboardingCreate) failed(ctx context.Context) (objectID string, landed, known bool) {
	if op == nil {
		return "", false, true
	}
	ctx = context.WithoutCancel(ctx)
	current, err := op.server.store.OnboardingCreate(ctx, op.claim.OwnerID, op.claim.OperationID)
	if err != nil {
		return "", false, false
	}
	if current.ObjectID != "" {
		return current.ObjectID, true, true
	}
	if err := op.server.store.ReleaseOnboardingCreate(ctx, op.claim.OwnerID, op.claim.OperationID); err != nil {
		return "", false, false
	}
	return "", false, true
}

// onboardingObjectMissing looks the operation's object up by its kind and
// reports whether it no longer exists. Only "no such row" is missing; any
// other read error is returned, never taken for missing.
func (s *Server) onboardingObjectMissing(ctx context.Context, kind, objectID string) (bool, error) {
	var err error
	switch kind {
	case "project":
		_, err = s.store.Project(ctx, objectID)
	case "workspace":
		_, err = s.store.Workspace(ctx, objectID)
	case "task":
		_, err = s.store.Task(ctx, objectID)
	default:
		return false, errors.New("unknown onboarding object kind")
	}
	if onboardingObjectGone(err) {
		return true, nil
	}
	return false, err
}

// onboardingObjectGone reports a lookup that found no such object.
func onboardingObjectGone(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// writeUnsettled answers a failed guide create whose object exists or whose
// outcome is unknown: never as "nothing was created".
func writeOnboardingUnsettled(writer http.ResponseWriter, kind, objectID string) {
	body := map[string]any{"ok": false, "error": "onboarding_create_unknown", "message": "保存结果不确定，请重新读取后再继续"}
	if objectID != "" {
		body["error"], body["message"] = "onboarding_create_incomplete", "已经创建，但后续步骤没有完成，请重新读取"
		body["kind"], body["object_id"] = kind, objectID
	}
	writeJSON(writer, http.StatusInternalServerError, body)
}

func (op *onboardingCreate) done() {
	if op != nil && op.unlock != nil {
		op.unlock()
		op.unlock = nil
	}
}
