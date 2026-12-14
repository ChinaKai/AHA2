package prompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPetTaskIdentityOwnsWorkspacePaths(t *testing.T) {
	cases := []struct {
		path string
		want []string
	}{
		{"templates/identity-pet-task.md", []string{"electronic avatar and partner", "How to decide", "Do not change project code", "pet-lab", "Unclosed"}},
		{"templates/zh-CN/identity-pet-task.md", []string{"分身和搭档", "怎么做决定", "不直接修改项目源码", "pet-lab", "未闭环"}},
	}
	common := []string{
		"core/identity.md", "core/principles.md", "core/loops.md", "core/agenda.md", "pet-lab/",
		"pet_update_core", "pet_write_worklog",
		"aha_pet_work_state", "inspection", "open_tasks", "created_by_pet=true", "owner_decision",
		"aha_capabilities", "pet_say", "pet_submit_idea",
		"aha_request_permission_change", "permissions", "`action`", "`input`", "pet_open_task",
	}
	for _, test := range cases {
		data, err := templateFiles.ReadFile(test.path)
		if err != nil {
			t.Fatal(err)
		}
		body := string(data)
		for _, want := range append(test.want, common...) {
			if !strings.Contains(body, want) {
				t.Fatalf("%s is missing %q:\n%s", test.path, want, body)
			}
		}
		for _, unwanted := range []string{
			"diary", "日记", "aha_create_provider", "aha_update_task_agent", "aha_list_prompt_templates",
			"aha_send_channel_message", "aha_reset_channel_binding", "aha_create_task",
		} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("%s still carries the command dump %q:\n%s", test.path, unwanted, body)
			}
		}
		// Measure the logical text: a CRLF checkout adds one \r per line that
		// never reaches the prompt as content. The ceiling covers the rules and
		// the reason behind each one; command lists still belong in
		// aha_capabilities.
		if runes := len([]rune(strings.ReplaceAll(body, "\r\n", "\n"))); runes > 7100 {
			t.Fatalf("%s grew back to %d runes; keep command lists in aha_capabilities:\n%s", test.path, runes, body)
		}
	}
}

func TestAvailableContextDoesNotDuplicatePetPaths(t *testing.T) {
	data, err := templateFiles.ReadFile("templates/section-available-context.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	for _, unwanted := range []string{"宠物核心设定", "宠物日记", "PetCorePaths", "PetDiaryPaths"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("available context still carries duplicate pet section %q:\n%s", unwanted, body)
		}
	}
}

// A builtin rewrite must not be hidden by an override that is merely a saved
// copy of the previous builtin, and must never discard a real customization.
// testdata/superseded holds the builtins as they were before the rewrite.
func TestPreviousBuiltinsAreSupersededWithoutOverwritingCustom(t *testing.T) {
	// Each directory is one generation of builtins that has since been rewritten.
	for _, snapshot := range []string{"superseded/en", "superseded/zh-CN", "superseded-2/en", "superseded-2/zh-CN", "superseded-3/en", "superseded-3/zh-CN", "superseded-4/en", "superseded-4/zh-CN", "superseded-5/en", "superseded-5/zh-CN", "superseded-6/en", "superseded-6/zh-CN", "superseded-7/en", "superseded-7/zh-CN", "superseded-8/en", "superseded-8/zh-CN", "superseded-9/en", "superseded-9/zh-CN", "superseded-10/en", "superseded-10/zh-CN", "superseded-11/en", "superseded-11/zh-CN"} {
		entries, err := os.ReadDir(filepath.Join("testdata", filepath.FromSlash(snapshot)))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			t.Fatalf("no previous builtins recorded for %s", snapshot)
		}
		for _, entry := range entries {
			path := filepath.Join("testdata", filepath.FromSlash(snapshot), entry.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			id := strings.Replace(strings.TrimSuffix(entry.Name(), ".md"), "-", ".", 1)
			if _, ok := builtinTemplate(id); !ok {
				t.Fatalf("%s does not name a builtin template (%s)", path, id)
			}
			body := strings.ReplaceAll(string(data), "\r\n", "\n")
			for _, legacy := range []string{body, strings.ReplaceAll(body, "\n", "\r\n")} {
				if !isSupersededBuiltinOverride(id, legacy) {
					t.Fatalf("previous builtin was not migrated: %s", path)
				}
				if isSupersededBuiltinOverride(id, legacy+"\nOwner custom instruction") {
					t.Fatalf("custom override would be overwritten: %s", path)
				}
			}
		}
	}
}
