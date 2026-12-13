package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// A create the setup guide sends (a project, a workspace or the first task)
// carries an operation id the browser keeps until the outcome is known, so a
// retry after a lost response, a reload or another tab taking the walk over
// sends the same id. The record binds that id, per owner, to the kind of
// object, the target scope (the project, or project and workspace), a hash of
// what was submitted and, once created, the object. The object id is written
// in the same transaction that inserts the object, and only while the record
// has none yet: a second create for the same operation rolls back instead of
// making a second object. Ordinary creates carry no id and are untouched.

// ErrOnboardingCreateTaken means the operation already has its object: the
// insert that tried to bind it was rolled back.
var ErrOnboardingCreateTaken = errors.New("onboarding create already has its object")

// OnboardingCreate is one guide create operation.
type OnboardingCreate struct {
	OwnerID     string
	OperationID string
	Kind        string
	Scope       string
	Fingerprint string
	ObjectID    string
}

type onboardingClaimKey struct{}

// WithOnboardingClaim makes the create of claim.Kind under ctx bind its object
// to the operation in the same transaction, or fail with
// ErrOnboardingCreateTaken when the operation already has one.
func WithOnboardingClaim(ctx context.Context, claim OnboardingCreate) context.Context {
	return context.WithValue(ctx, onboardingClaimKey{}, claim)
}

// withoutOnboardingClaim keeps the claim from binding objects created while
// setting up the claimed one (a project's knowledge container).
func withoutOnboardingClaim(ctx context.Context) context.Context {
	return context.WithValue(ctx, onboardingClaimKey{}, nil)
}

func onboardingClaim(ctx context.Context, kind string) (OnboardingCreate, bool) {
	claim, ok := ctx.Value(onboardingClaimKey{}).(OnboardingCreate)
	return claim, ok && claim.Kind == kind
}

// bindOnboardingClaim writes objectID into the operation the context names,
// inside the transaction that creates the object.
func bindOnboardingClaim(ctx context.Context, tx snapshotExecer, kind, objectID string) error {
	claim, ok := onboardingClaim(ctx, kind)
	if !ok {
		return nil
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE onboarding_creates SET object_id=?, updated_at=?
		WHERE owner_id=? AND operation_id=? AND kind=? AND scope=? AND fingerprint=? AND object_id=''`,
		objectID, timeString(time.Now().UTC()), claim.OwnerID, claim.OperationID, claim.Kind, claim.Scope, claim.Fingerprint)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows != 1 {
		if err != nil {
			return err
		}
		return ErrOnboardingCreateTaken
	}
	return nil
}

// inClaimTx runs insert and binds its object to the claimed operation in one
// transaction.
func (s *Store) inClaimTx(ctx context.Context, kind, objectID string, insert func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insert(tx); err != nil {
		return err
	}
	if err := bindOnboardingClaim(ctx, tx, kind, objectID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrateOnboardingCreates(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=195)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS onboarding_creates(
			owner_id TEXT NOT NULL,
			operation_id TEXT NOT NULL,
			kind TEXT NOT NULL CHECK(kind IN ('project','workspace','task')),
			scope TEXT NOT NULL DEFAULT '',
			fingerprint TEXT NOT NULL,
			object_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY(owner_id,operation_id)
		);
		INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(195,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

// ReserveOnboardingCreate records the operation, or returns the record it
// already has (reserved false). It never touches an existing record.
func (s *Store) ReserveOnboardingCreate(ctx context.Context, item OnboardingCreate) (OnboardingCreate, bool, error) {
	now := timeString(time.Now().UTC())
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO onboarding_creates(owner_id,operation_id,kind,scope,fingerprint,object_id,created_at,updated_at)
		VALUES(?,?,?,?,?,'',?,?) ON CONFLICT(owner_id,operation_id) DO NOTHING`,
		item.OwnerID, item.OperationID, item.Kind, item.Scope, item.Fingerprint, now, now)
	if err != nil {
		return OnboardingCreate{}, false, err
	}
	if rows, err := result.RowsAffected(); err != nil {
		return OnboardingCreate{}, false, err
	} else if rows == 1 {
		item.ObjectID = ""
		return item, true, nil
	}
	existing, err := s.OnboardingCreate(ctx, item.OwnerID, item.OperationID)
	return existing, false, err
}

// OnboardingCreate reads one operation.
func (s *Store) OnboardingCreate(ctx context.Context, ownerID, operationID string) (OnboardingCreate, error) {
	item := OnboardingCreate{OwnerID: ownerID, OperationID: operationID}
	err := s.db.QueryRowContext(ctx, `
		SELECT kind,scope,fingerprint,object_id FROM onboarding_creates WHERE owner_id=? AND operation_id=?`,
		ownerID, operationID).Scan(&item.Kind, &item.Scope, &item.Fingerprint, &item.ObjectID)
	if err != nil {
		return OnboardingCreate{}, err
	}
	return item, nil
}

// RetargetOnboardingCreate replaces the content an operation without an
// object was for (an earlier attempt created nothing). An operation keeps its
// owner, kind and scope: only a record with the same ones changes, and none
// once the operation has its object.
func (s *Store) RetargetOnboardingCreate(ctx context.Context, item OnboardingCreate) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE onboarding_creates SET fingerprint=?, updated_at=?
		WHERE owner_id=? AND operation_id=? AND kind=? AND scope=? AND object_id=''`,
		item.Fingerprint, timeString(time.Now().UTC()), item.OwnerID, item.OperationID, item.Kind, item.Scope)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

// ReopenOnboardingCreate frees an operation whose object has since been
// deleted, for this attempt's content: the owner removed what it made, so a
// retry creates again instead of answering with an object that is gone. It
// reopens only within the operation's owner, kind and scope.
func (s *Store) ReopenOnboardingCreate(ctx context.Context, item OnboardingCreate, goneObjectID string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE onboarding_creates SET fingerprint=?, object_id='', updated_at=?
		WHERE owner_id=? AND operation_id=? AND kind=? AND scope=? AND object_id=?`,
		item.Fingerprint, timeString(time.Now().UTC()), item.OwnerID, item.OperationID, item.Kind, item.Scope, goneObjectID)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

// ReleaseOnboardingCreate forgets an operation whose create failed without
// making its object, so a corrected retry can use the same id. An operation
// with an object is kept.
func (s *Store) ReleaseOnboardingCreate(ctx context.Context, ownerID, operationID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM onboarding_creates WHERE owner_id=? AND operation_id=? AND object_id=''`,
		ownerID, strings.TrimSpace(operationID))
	return err
}
