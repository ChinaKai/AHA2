package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestClosePetLedgerEntryMovesOnlySelectedLineAndLogs(t *testing.T) {
	f := newPetDeskFixture(t)
	const original = "# 清单\r\n\r\n- waiting | 2026-09-03 | 同名 | 留下  |\r\n* [Waiting]  | 2026-09-03 | 同名 | 移走  |\r\n\r\n## 已关闭\r\n- done | 旧条\r\n\r\n## 备注\r\n  这一行原样保留"
	const expected = "# 清单\r\n\r\n- waiting | 2026-09-03 | 同名 | 留下  |\r\n\r\n## 已关闭\r\n* done  | 2026-09-03 | 同名 | 移走  |\r\n- done | 旧条\r\n\r\n## 备注\r\n  这一行原样保留"
	if err := f.service.PetSaveWorkbenchDocument(f.ctx, "core", "loops.md", original); err != nil {
		t.Fatal(err)
	}
	if err := f.service.PetWriteWorklog(f.ctx, "", "原记录"); err != nil {
		t.Fatal(err)
	}
	if err := f.service.ClosePetLedgerEntry(f.ctx, "loops.md", petLedgerHash(original), 4, "done"); err != nil {
		t.Fatal(err)
	}
	root := f.service.petWorkspaceRoot(f.ctx)
	raw, err := os.ReadFile(filepath.Join(root, petCoreLoopsPath))
	if err != nil || string(raw) != expected {
		t.Fatalf("content=%q err=%v", raw, err)
	}
	notes, err := os.ReadFile(filepath.Join(root, "worklog", f.now.Local().Format("2006-01-02")+".md"))
	if err != nil || string(notes) != "原记录\n- owner 在工作台把「同名」标为已解决\n" {
		t.Fatalf("worklog=%q err=%v", notes, err)
	}
	if err := f.service.ClosePetLedgerEntry(f.ctx, "loops.md", petLedgerHash(original), 3, "cancelled"); !errors.Is(err, ErrPetLedgerChanged) {
		t.Fatalf("expected conflict, got %v", err)
	}
	after, err := os.ReadFile(filepath.Join(root, petCoreLoopsPath))
	if err != nil || string(after) != expected {
		t.Fatalf("stale write changed %q err=%v", after, err)
	}
}

func TestClosePetLedgerEntryCreatesArchiveAndRejectsConcurrentSnapshot(t *testing.T) {
	f := newPetDeskFixture(t)
	const original = "# 议程\n- next | 后续测试"
	if err := f.service.PetSaveWorkbenchDocument(f.ctx, "core", "agenda.md", original); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			results <- f.service.ClosePetLedgerEntry(f.ctx, "agenda.md", petLedgerHash(original), 2, "cancelled")
		}()
	}
	group.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrPetLedgerChanged):
			conflict++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("success=%d conflict=%d", success, conflict)
	}
	updated := "# 议程\n\n## 已关闭\n- cancelled | 后续测试"
	if err := f.service.ClosePetLedgerEntry(f.ctx, "agenda.md", petLedgerHash(updated), 4, "done"); err == nil {
		t.Fatal("closed line accepted again")
	}
	view, err := f.service.PetWorkbench(f.ctx)
	if err != nil || view.Desk == nil || view.Desk.AgendaTotal != 0 || len(view.Worklog) != 1 ||
		strings.Count(view.Worklog[0].Content, "owner 在工作台把「后续测试」标为不做了") != 1 {
		t.Fatalf("workbench after close: %+v err=%v", view, err)
	}
	for _, doc := range view.Core {
		if doc.Name == "agenda.md" {
			if doc.Content != updated || doc.Ledger.Hash != petLedgerHash(updated) || len(doc.Ledger.Lines) != 0 {
				t.Fatalf("agenda after close: %+v", doc)
			}
			return
		}
	}
	t.Fatal("missing agenda")
}

func TestPetWorkbenchOverviewSkipsDocumentsAndHistory(t *testing.T) {
	f := newPetDeskFixture(t)
	f.task("recent", domain.TaskActive, 0)
	for _, status := range []string{"pending", "approved", "executing"} {
		if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
			ID: status, Kind: "idea", Status: status, Title: status, CreatedAt: f.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.service.PetWriteWorklog(f.ctx, "", "full record"); err != nil {
		t.Fatal(err)
	}
	full, err := f.service.PetWorkbench(f.ctx)
	if err != nil || len(full.Core) == 0 || len(full.Worklog) != 1 || len(full.Approvals) != 3 || full.Desk == nil || full.Desk.RecentTotal != 1 {
		t.Fatalf("records: %+v err=%v", full, err)
	}
	// A light read should succeed even if the record directory cannot be read.
	worklog := filepath.Join(f.service.petWorkspaceRoot(f.ctx), "worklog")
	if err := os.Rename(worklog, worklog+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(worklog, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	var timing petWorkbenchTiming
	overview, err := f.service.PetWorkbenchWithOptions(f.ctx, PetWorkbenchOptions{
		OverviewOnly: true, trace: func(value petWorkbenchTiming) { timing = value },
	})
	if timing.Core != 0 || timing.Worklog != 0 || timing.Total <= 0 {
		t.Fatalf("overview timings: %+v", timing)
	}
	if err != nil || len(overview.Core) != 0 || len(overview.Worklog) != 0 || len(overview.Approvals) != 2 ||
		overview.ApprovalTotal != full.ApprovalTotal || overview.Desk == nil || overview.Desk.ProgressTotal != full.Desk.ProgressTotal ||
		overview.Inspection == nil || len(overview.ApprovalCounts) != len(full.ApprovalCounts) {
		t.Fatalf("overview: %+v err=%v", overview, err)
	}
}
