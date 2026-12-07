package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetCorrectionHistoryShowsEveryStateNewestFirstUpToFifty(t *testing.T) {
	f := newPetInsightsFixture(t)
	if records, err := f.service.PetCorrectionHistory(f.ctx); err != nil || len(records) != 0 {
		t.Fatalf("empty history = %+v err=%v", records, err)
	}
	correction := func(id, note, status string, age time.Duration) {
		t.Helper()
		detail := fmt.Sprintf(`{"approval_id":"a-%s","kind":"delete_workspace","title":"删除 %s","owner_note":%q}`, id, id, note)
		if err := f.database.AppendPetEvent(f.ctx, domain.PetEvent{
			ID: "pet_event_" + id, At: f.now.Add(-age).UTC(), Actor: "owner", Kind: petCorrectionEventKind, Detail: detail, Status: status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	correction("absorbed", "已经写进原则", "absorbed", time.Hour)
	correction("fresh", "还要留着对比", "open", 2*time.Hour)
	correction("edge", "刚好七天", "open", petCorrectionMaxAge)               // still inside: the cutoff is inclusive
	correction("expired", "过期了", "open", petCorrectionMaxAge+time.Second) // a second past seven days
	correction("silent", "", "open", 3*time.Hour)                         // no written reason: not a correction
	// Other kinds never appear.
	f.event("pet", "task_created", "task-x", f.now)

	records, err := f.service.PetCorrectionHistory(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, record := range records {
		got = append(got, record.ApprovalID+":"+record.State)
	}
	want := "a-absorbed:absorbed a-fresh:open a-edge:open a-expired:expired"
	if strings.Join(got, " ") != want {
		t.Fatalf("history = %q, want %q", strings.Join(got, " "), want)
	}
	if records[1].Title != "删除 fresh" || records[1].OwnerNote != "还要留着对比" || !records[1].At.Equal(f.now.Add(-2*time.Hour).UTC()) {
		t.Fatalf("record fields = %+v", records[1])
	}

	// The newest 50, whatever their state.
	for index := 0; index < petCorrectionHistoryLimit+5; index++ {
		correction(fmt.Sprintf("bulk-%02d", index), "note", "absorbed", time.Duration(index)*time.Second)
	}
	records, err = f.service.PetCorrectionHistory(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != petCorrectionHistoryLimit || records[0].ApprovalID != "a-bulk-00" {
		t.Fatalf("limit: %d records, first %+v", len(records), records[0])
	}
}

func TestPetInsightsAddsRecordsOnlyWhenAsked(t *testing.T) {
	f := newPetInsightsFixture(t)
	plain, err := f.service.PetInsights(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain.CorrectionHistory != nil || plain.Ledgers != nil {
		t.Fatalf("the overview read must not carry records data: %+v", plain)
	}
	records, err := f.service.PetInsights(f.ctx, nil, PetInsightsOptions{Records: true})
	if err != nil {
		t.Fatal(err)
	}
	if records.CorrectionHistory == nil || len(*records.CorrectionHistory) != 0 || records.CorrectionsError != "" || len(records.Ledgers) != 2 {
		t.Fatalf("records read = %+v", records)
	}
}

func TestPetLedgerStatusCountsUseTheSharedParser(t *testing.T) {
	f := newPetDeskFixture(t)
	root := f.service.petWorkspaceRoot(f.ctx)
	if err := os.MkdirAll(filepath.Join(root, "core"), 0o700); err != nil {
		t.Fatal(err)
	}
	loops := "# 开放闭环\n- 每项写：状态（open/waiting/blocked）| 事项 | 下一步 | 关闭条件\n- open | a | b | c\n- open | d | e | f\n- waiting | g | h | i\n  - blocked | 缩进 | x | y\n## 已关闭\n- done | 关了 | - | -\n"
	agenda := "# 自主议程\n- next | a | b | c | 否\n- [Waiting] | d | e | f | 是\n"
	for name, content := range map[string]string{petCoreLoopsPath: loops, petCoreAgendaPath: agenda} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	counts := f.service.PetLedgerStatusCounts(f.ctx)
	if len(counts) != 2 || counts[0].Name != "loops.md" || counts[0].Total != 3 || counts[0].Counts["open"] != 2 || counts[0].Counts["waiting"] != 1 || counts[0].Counts["done"] != 0 {
		t.Fatalf("loops counts = %+v", counts)
	}
	if counts[1].Name != "agenda.md" || counts[1].Total != 2 || counts[1].Counts["next"] != 1 || counts[1].Counts["waiting"] != 1 {
		t.Fatalf("agenda counts = %+v", counts[1])
	}
}
