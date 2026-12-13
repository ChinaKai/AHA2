package store

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The object id is bound in the insert's transaction, so two creates under
// one claim make one object even without the HTTP layer's lock.
func TestOnboardingClaimBindsOneObject(t *testing.T) {
	ctx := t.Context()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	claim := OnboardingCreate{OwnerID: "owner", OperationID: "op_store_00001", Kind: "project", Fingerprint: "fp"}
	if _, reserved, err := database.ReserveOnboardingCreate(ctx, claim); err != nil || !reserved {
		t.Fatalf("reserve = %v %v", reserved, err)
	}
	if again, reserved, err := database.ReserveOnboardingCreate(ctx, claim); err != nil || reserved || again.ObjectID != "" {
		t.Fatalf("second reserve = %+v %v %v", again, reserved, err)
	}
	claimed := WithOnboardingClaim(ctx, claim)
	results := make([]error, 6)
	var wg sync.WaitGroup
	for index := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[index] = database.CreateProject(claimed, domain.Project{
				ID: domain.NewID("project"), Name: "Claimed", ProjectType: "folder", CreatedAt: now, UpdatedAt: now,
			})
		}()
	}
	wg.Wait()
	made := 0
	for _, err := range results {
		switch {
		case err == nil:
			made++
		case !errors.Is(err, ErrOnboardingCreateTaken) && !isBusy(err):
			t.Fatalf("create = %v", err)
		}
	}
	projects, err := database.ListProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	named := []domain.Project{}
	for _, item := range projects {
		if item.Name == "Claimed" {
			named = append(named, item)
		}
	}
	record, err := database.OnboardingCreate(ctx, "owner", "op_store_00001")
	if err != nil {
		t.Fatal(err)
	}
	if made != 1 || len(named) != 1 || record.ObjectID != named[0].ID {
		t.Fatalf("made=%d projects=%d record=%+v", made, len(named), record)
	}
	// A bound operation is neither retargeted nor released.
	if changed, err := database.RetargetOnboardingCreate(ctx, OnboardingCreate{OwnerID: "owner", OperationID: "op_store_00001", Kind: "project", Fingerprint: "other"}); err != nil || changed {
		t.Fatalf("retarget bound = %v %v", changed, err)
	}
	if err := database.ReleaseOnboardingCreate(ctx, "owner", "op_store_00001"); err != nil {
		t.Fatal(err)
	}
	if record, err := database.OnboardingCreate(ctx, "owner", "op_store_00001"); err != nil || record.ObjectID != named[0].ID {
		t.Fatalf("after release = %+v %v", record, err)
	}
	// A claim for another kind, or a mismatched fingerprint, binds nothing.
	workspaceClaim := OnboardingCreate{OwnerID: "owner", OperationID: "op_store_00002", Kind: "workspace", Scope: named[0].ID, Fingerprint: "fp"}
	if _, _, err := database.ReserveOnboardingCreate(ctx, workspaceClaim); err != nil {
		t.Fatal(err)
	}
	stale := workspaceClaim
	stale.Fingerprint = "stale"
	err = database.CreateWorkspace(WithOnboardingClaim(ctx, stale), domain.Workspace{
		ID: domain.NewID("workspace"), ProjectID: named[0].ID, Name: "w", Locality: "local", Transport: "native", RootPath: "/tmp/w", CreatedAt: now, UpdatedAt: now,
	})
	if !errors.Is(err, ErrOnboardingCreateTaken) {
		t.Fatalf("stale claim create = %v", err)
	}
	if items, err := database.ListWorkspaces(ctx, named[0].ID); err != nil || len(items) != 0 {
		t.Fatalf("stale claim left workspaces %v %v", items, err)
	}
	// Ordinary creates are untouched by a claim of another kind.
	if err := database.CreateWorkspace(WithOnboardingClaim(ctx, claim), domain.Workspace{
		ID: domain.NewID("workspace"), ProjectID: named[0].ID, Name: "w", Locality: "local", Transport: "native", RootPath: "/tmp/w", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func isBusy(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "database is locked"))
}
