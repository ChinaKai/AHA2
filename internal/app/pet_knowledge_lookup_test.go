package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// petKnowledgeLookupFixture is a vault with more than one page of project
// entries, two same-named documents under different topics and a document in
// another project the slug lookup must never reach. The vault adds a
// generated index.md for each of the three sub-directories, so the project
// lists 63 entries.
func petKnowledgeLookupFixture(t *testing.T) *petTaskFixture {
	t.Helper()
	withUnsetEnv(t, knowledgeVaultReadProjectsEnv)
	fixture := newPetTaskFixture(t)
	if _, err := fixture.service.OwnerAssistant(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: fixture.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := fixture.database.CreateProject(fixture.ctx, domain.Project{
		ID: "project_other", Name: "Lookup", ProjectType: "folder",
		KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	doc := func(id, title, extra string) string {
		return "---\nid: " + id + "\ntitle: " + title + "\nscope: project\nproject_id: project_other\ntype: practice\nstatus: verified\n" + extra + "---\n" + title + " 正文。\n"
	}
	files := map[string]string{
		"projects/other/index.md":                                "---\nid: knowledge_root_project_other\ntitle: 其他项目\nscope: project\nproject_id: project_other\ntype: navigation\nstatus: verified\nis_index: true\n---\n入口。\n",
		"projects/other/topic-a/dual-view-aggregation.md":        doc("k_dual_a", "双视图 A", ""),
		"projects/other/topic-b/dual-view-aggregation.md":        doc("k_dual_b", "双视图 B", ""),
		"projects/other/topic-a/dual-view-window-constraints.md": doc("k_window", "窗口约束", ""),
		"projects/other/topic-a/renamed-file.md":                 doc("k_custom", "自定义 slug", "slug: custom-entry\n"),
		"projects/pet/index.md":                                  "---\nid: knowledge_root_project_pet\ntitle: 宠物项目\nscope: project\nproject_id: project_pet\ntype: navigation\nstatus: verified\nis_index: true\n---\n入口。\n",
		"projects/pet/private-note.md":                           "---\nid: k_pet_private\ntitle: 别的项目\nscope: project\nproject_id: project_pet\ntype: practice\nstatus: verified\n---\n不应出现。\n",
		"global/index.md":                                        "---\nid: knowledge_root_global\ntitle: 全局首页\nscope: global\ntype: navigation\nstatus: verified\nis_index: true\n---\n全局入口。\n",
		"global/general/dual-view-window-constraints.md":         "---\nid: k_global_window\ntitle: 全局同名\nscope: global\ntype: practice\nstatus: verified\n---\n全局正文。\n",
	}
	for i := 0; i < 55; i++ {
		files[fmt.Sprintf("projects/other/bulk/bulk-%02d.md", i)] = doc(fmt.Sprintf("k_bulk_%02d", i), fmt.Sprintf("批量 %02d", i), "")
	}
	fixture.service.knowledgeVault = buildVaultReadManager(t, true, files)
	fixture.service.knowledgeVaultRuntimeRead = true
	return fixture
}

func petKnowledgeCall(t *testing.T, f *petTaskFixture, action, input string) (string, error) {
	t.Helper()
	return f.service.PetMCPToolForTask(f.ctx, petTaskID, "aha_knowledge_read",
		json.RawMessage(`{"action":"`+action+`","input":`+input+`}`))
}

func TestPetKnowledgeListSearchAndPages(t *testing.T) {
	f := petKnowledgeLookupFixture(t)
	decode := func(raw string) PetKnowledgeView {
		t.Helper()
		var view PetKnowledgeView
		if err := json.Unmarshal([]byte(raw), &view); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return view
	}

	// Without the new fields the list keeps its old shape: first 20 entries.
	raw, err := petKnowledgeCall(t, f, "list", `{"scope":"project","project_id":"project_other"}`)
	if err != nil {
		t.Fatal(err)
	}
	first := decode(raw)
	if len(first.Entries) != 20 || first.Total != 63 || first.Offset != 0 || !first.HasMore || first.NextOffset == nil || *first.NextOffset != 20 {
		t.Fatalf("default page: entries=%d total=%d offset=%d more=%v next=%v", len(first.Entries), first.Total, first.Offset, first.HasMore, first.NextOffset)
	}

	// Paging walks the whole library exactly once and ends without next_offset.
	seen := map[string]bool{}
	offset := 0
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("paging did not terminate")
		}
		raw, err := petKnowledgeCall(t, f, "list", fmt.Sprintf(`{"project_id":"project_other","limit":50,"offset":%d}`, offset))
		if err != nil {
			t.Fatal(err)
		}
		page := decode(raw)
		for _, entry := range page.Entries {
			if seen[entry.ID] {
				t.Fatalf("entry %s repeated across pages", entry.ID)
			}
			seen[entry.ID] = true
			if entry.ProjectID != "project_other" || !strings.HasPrefix(entry.Path, "projects/other/") {
				t.Fatalf("entry outside the library: %+v", entry)
			}
		}
		if page.NextOffset == nil {
			if page.HasMore || strings.Contains(raw, "next_offset") {
				t.Fatalf("last page still advertises more: %s", raw)
			}
			break
		}
		offset = *page.NextOffset
	}
	if len(seen) != 63 || seen["k_pet_private"] || seen["k_global_window"] {
		t.Fatalf("paged %d entries: %v", len(seen), seen)
	}

	// An offset past the end is an empty page, not an error.
	raw, err = petKnowledgeCall(t, f, "list", `{"project_id":"project_other","offset":500}`)
	if page := decode(raw); err != nil || len(page.Entries) != 0 || page.Total != 63 || page.HasMore {
		t.Fatalf("offset past end: %s %v", raw, err)
	}
	if _, err := petKnowledgeCall(t, f, "list", `{"project_id":"project_other","offset":-1}`); err == nil {
		t.Fatal("negative offset was accepted")
	}

	// query matches title, slug and path, case-insensitively.
	for query, want := range map[string][]string{
		"DUAL-VIEW":    {"k_dual_a", "k_dual_b", "k_window"},
		"窗口约束":         {"k_window"},
		"custom-entry": {"k_custom"},
		"topic-b/dual": {"k_dual_b"},
		"no-such-term": {},
	} {
		raw, err := petKnowledgeCall(t, f, "list", fmt.Sprintf(`{"project_id":"project_other","query":%q}`, query))
		if err != nil {
			t.Fatal(err)
		}
		page := decode(raw)
		got := map[string]bool{}
		for _, entry := range page.Entries {
			got[entry.ID] = true
		}
		if len(got) != len(want) || page.Total != len(want) || page.Query != query {
			t.Fatalf("query %q: %s", query, raw)
		}
		for _, id := range want {
			if !got[id] {
				t.Fatalf("query %q missed %s: %s", query, id, raw)
			}
		}
	}
}

func TestPetKnowledgeGetBySlugOrRelativeLink(t *testing.T) {
	f := petKnowledgeLookupFixture(t)
	get := func(input string) (PetKnowledgeDetail, error) {
		t.Helper()
		raw, err := petKnowledgeCall(t, f, "get", input)
		if err != nil {
			return PetKnowledgeDetail{}, err
		}
		var detail PetKnowledgeDetail
		if err := json.Unmarshal([]byte(raw), &detail); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return detail, nil
	}
	for _, tc := range []struct{ input, want string }{
		// Bare slug, with or without .md, and a link with anchor.
		{`{"project_id":"project_other","slug":"dual-view-window-constraints"}`, "k_window"},
		{`{"project_id":"project_other","slug":"dual-view-window-constraints.md"}`, "k_window"},
		{`{"project_id":"project_other","slug":"./dual-view-window-constraints.md#rules"}`, "k_window"},
		// A frontmatter slug and the file name both resolve.
		{`{"project_id":"project_other","slug":"custom-entry"}`, "k_custom"},
		{`{"project_id":"project_other","slug":"renamed-file.md"}`, "k_custom"},
		// Directories in the link pick one of two same-named documents.
		{`{"project_id":"project_other","slug":"../topic-b/dual-view-aggregation.md"}`, "k_dual_b"},
		{`{"project_id":"project_other","slug":"topic-a/dual-view-aggregation.md"}`, "k_dual_a"},
		// Same name in global scope resolves to the global entry only.
		{`{"scope":"global","slug":"dual-view-window-constraints.md"}`, "k_global_window"},
		// knowledge_id still wins over slug.
		{`{"knowledge_id":"k_window","slug":"no-such-entry"}`, "k_window"},
	} {
		detail, err := get(tc.input)
		if err != nil || detail.ID != tc.want || !strings.Contains(detail.Body, "正文") {
			t.Fatalf("%s -> %+v, %v", tc.input, detail.PetKnowledgeBrief, err)
		}
	}

	// Two documents share the name: the error names both, never picks one.
	_, err := get(`{"project_id":"project_other","slug":"dual-view-aggregation.md"}`)
	if coded, ok := AsCodedError(err); !ok || coded.Code != ErrCodeKnowledgeAmbiguous ||
		!strings.Contains(err.Error(), "k_dual_a (projects/other/topic-a/dual-view-aggregation.md)") ||
		!strings.Contains(err.Error(), "k_dual_b (projects/other/topic-b/dual-view-aggregation.md)") {
		t.Fatalf("ambiguous slug: %v", err)
	}

	// Another project's document and unknown names are not found; scope is
	// required as before, and links that leave the library are refused.
	for _, input := range []string{
		`{"project_id":"project_other","slug":"private-note"}`,
		`{"project_id":"project_other","slug":"../../pet/private-note.md"}`,
		`{"project_id":"project_other","slug":"missing.md"}`,
	} {
		if _, err := get(input); err == nil {
			t.Fatalf("%s resolved", input)
		} else if coded, ok := AsCodedError(err); !ok || coded.Code != ErrCodeKnowledgeNotFound {
			t.Fatalf("%s: %v", input, err)
		}
	}
	for _, input := range []string{
		`{"slug":"dual-view-window-constraints"}`,
		`{"project_id":"project_other","slug":"/etc/passwd"}`,
		`{"project_id":"project_other","slug":"topic-a/../../../etc/passwd"}`,
		`{"project_id":"project_other","slug":"https://example.test/x.md"}`,
		`{"project_id":"project_other"}`,
		`{}`,
	} {
		if detail, err := get(input); err == nil {
			t.Fatalf("%s resolved to %s", input, detail.ID)
		}
	}

	// Read permission is unchanged: without view_tasks/manage_knowledge the
	// slug path is refused like the ID path.
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: f.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(false), AllowManageKnowledge: boolPointer(false),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := get(`{"project_id":"project_other","slug":"dual-view-window-constraints"}`); err == nil {
		t.Fatal("slug lookup ignored the read permission")
	}
	if _, err := petKnowledgeCall(t, f, "list", `{"project_id":"project_other","query":"dual"}`); err == nil {
		t.Fatal("search ignored the read permission")
	}
}

func TestParsePetKnowledgeRef(t *testing.T) {
	for raw, want := range map[string]petKnowledgeRef{
		"slug":                   {stem: "slug"},
		"Slug.MD":                {stem: "Slug"},
		"./a/b.md?x=1#h":         {stem: "b", suffix: "a/b.md"},
		"../../topic/name":       {stem: "name", suffix: "topic/name.md"},
		`topic\name.md`:          {stem: "name", suffix: "topic/name.md"},
		"projects//other/./x.md": {stem: "x", suffix: "projects/other/x.md"},
	} {
		got, err := parsePetKnowledgeRef(raw)
		if err != nil || got != want {
			t.Errorf("%q -> %+v, %v; want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "  ", "#only", "/abs.md", "a/../b.md", "file://x.md", ".md", "../", "a\x00b"} {
		if got, err := parsePetKnowledgeRef(raw); err == nil {
			t.Errorf("%q accepted as %+v", raw, got)
		}
	}
}
