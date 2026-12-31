package prompt

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestBuildAppendsOwnerLanguageDirective(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	base := BuildInput{
		Project:   domain.Project{Name: "Project"},
		Workspace: domain.Workspace{Name: "Workspace", RootPath: "/repo", Transport: "native"},
		Task: domain.Task{
			ID: "task-language", Code: "task-language", Title: "Language", TaskWorkspacePath: "/repo",
			CollaborationMode: "single", MaxAgents: 1,
		},
		Agent:       domain.TaskAgent{AgentID: "main", Role: "main"},
		Snapshot:    domain.RuntimeConfigSnapshot{Backend: "codex"},
		UserMessage: "hello",
	}
	tests := []struct {
		language string
		want     string
	}{
		{language: domain.LanguageEnglish, want: "Use English for your user-facing answer"},
		{language: domain.LanguageSimplified, want: "默认用简体中文"},
		{language: domain.LanguageAuto, want: "Owner's latest message"},
	}
	for _, test := range tests {
		input := base
		input.Language = test.language
		result, err := engine.Build(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.EffectivePrompt, test.want) {
			t.Fatalf("language %q prompt missing %q", test.language, test.want)
		}
		if test.language == domain.LanguageSimplified && !strings.Contains(result.EffectivePrompt, "你是本 Task 的 Main") {
			t.Fatalf("zh-CN prompt did not use translated resident templates")
		}
		if test.language == domain.LanguageEnglish && !strings.Contains(result.EffectivePrompt, "You are this Task's Main") {
			t.Fatalf("en-US prompt did not use English resident templates")
		}
		if test.language == domain.LanguageEnglish && regexp.MustCompile(`\p{Han}`).MatchString(result.EffectivePrompt) {
			t.Fatalf("en-US prompt contains Chinese control text: %s", result.EffectivePrompt)
		}
	}
}

func TestPetIdentityTemplateFollowsLanguage(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	byID := func(language string) string {
		templates, err := engine.TemplatesForLanguage(ctx, language)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range templates {
			if item.ID == "identity.pet-task" {
				return item.Content
			}
		}
		t.Fatal("identity.pet-task template missing")
		return ""
	}
	english := byID(domain.LanguageEnglish)
	if !strings.Contains(english, "You are AHA2's pet") || regexp.MustCompile(`\p{Han}`).MatchString(english) {
		t.Fatalf("en-US pet identity is not English: %s", english)
	}
	chinese := byID(domain.LanguageSimplified)
	if !strings.Contains(chinese, "你是 AHA2 的宠物") {
		t.Fatalf("zh-CN pet identity changed: %s", chinese)
	}
}

func TestEnglishPromptControlTextHasNoChinese(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	entry := func(id, scope, title string) domain.KnowledgeEntry {
		return domain.KnowledgeEntry{
			ID: id, Scope: scope, Title: title, Body: "English body.", Slug: id,
			Type: "practice", Revision: 1, Status: "verified",
		}
	}
	result, err := engine.Build(ctx, BuildInput{
		Project:   domain.Project{Name: "Project"},
		Workspace: domain.Workspace{Name: "Workspace", RootPath: "/repo", Transport: "native"},
		Task: domain.Task{
			ID: "task-language", Code: "task-language", Title: "Language", TaskWorkspacePath: "/repo",
			CollaborationMode: "single", MaxAgents: 1,
		},
		Agent:            domain.TaskAgent{AgentID: "main", Role: "main"},
		Snapshot:         domain.RuntimeConfigSnapshot{Backend: "codex"},
		UserMessage:      "hello",
		Language:         domain.LanguageEnglish,
		KnowledgeEnabled: true,
		GlobalKnowledge:  []domain.KnowledgeEntry{entry("global-entry", "global", "Global Entry")},
		ProjectKnowledge: []domain.KnowledgeEntry{entry("project-entry", "project", "Project Entry")},
		StaleKnowledge:   []domain.KnowledgeEntry{entry("stale-entry", "project", "Stale Entry")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`\p{Han}`).MatchString(result.EffectivePrompt) {
		t.Fatalf("en-US prompt with knowledge contains Chinese control text: %s", result.EffectivePrompt)
	}
}

func TestChinesePromptTemplatesParse(t *testing.T) {
	for _, item := range builtinTemplates {
		name := strings.ReplaceAll(item.ID, ".", "-") + ".md"
		data, err := templateFiles.ReadFile("templates/zh-CN/" + name)
		if err != nil {
			continue
		}
		if _, err := template.New(item.ID).Parse(string(data)); err != nil {
			t.Fatalf("%s: %v", item.ID, err)
		}
	}
}

func TestTemplatesForLanguageLocalizesCatalog(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	templates, err := engine.TemplatesForLanguage(ctx, domain.LanguageSimplified)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range templates {
		if item.ID != "core.default" {
			continue
		}
		found = true
		if item.Name != "AHA 核心边界" {
			t.Fatalf("zh-CN core name = %q", item.Name)
		}
		if !strings.Contains(item.Content, "这份提示词是 AHA 给你的工作约定") {
			t.Fatalf("zh-CN core content was not translated: %q", item.Content)
		}
	}
	if !found {
		t.Fatal("core.default template missing")
	}
}

// The Time management rules are resident boundary rules, so both language
// variants must carry the whole section, not only the heading.
func TestCoreDefaultTemplatesCarryTimeManagement(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path    string
		markers []string
	}{
		{
			path: "templates/core-default.md",
			markers: []string{
				"## Time management",
				"send the request first instead of making them wait on you",
				"start long-running tests, builds, and similar work first",
				"Mark the item as waiting and move on",
				"do not leave the previous item half-done or lose its evidence",
			},
		},
		{
			path: "templates/zh-CN/core-default.md",
			markers: []string{
				"## 时间管理",
				"先把请求发出去，别让对方干等",
				"挂测、构建这类长耗时的事也先启动",
				"发出后把这件事标成等待",
				"不把上一件做半截，不丢证据",
			},
		},
	}
	for _, tc := range cases {
		data, err := templateFiles.ReadFile(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		body := string(data)
		for _, marker := range tc.markers {
			if !strings.Contains(body, marker) {
				t.Errorf("%s is missing %q", tc.path, marker)
			}
		}
	}

	builtin, ok := builtinTemplate("core.default")
	if !ok {
		t.Fatal("core.default builtin missing")
	}
	if builtin.Version != 5 {
		t.Fatalf("core.default builtin version = %d, want 5 after the Time management change", builtin.Version)
	}
	spec, ok := entryAnchorSpecByLegacyID("core.default")
	if !ok {
		t.Fatal("core.default anchor spec missing")
	}
	if spec.FrozenVersion != builtin.Version {
		t.Fatalf("core.default frozen at v%d but builtin is v%d", spec.FrozenVersion, builtin.Version)
	}
}

func TestMailTemplateMetadata(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	for language, name := range map[string]string{domain.LanguageSimplified: "邮件上下文文件", domain.LanguageEnglish: "Mail Context File"} {
		templates, err := engine.TemplatesForLanguage(ctx, language)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, item := range templates {
			if item.ID == "context.mail" {
				found = true
				if item.Name != name || !strings.Contains(item.Description, "mail.md") || (language == domain.LanguageEnglish && regexp.MustCompile(`\p{Han}`).MatchString(item.Description)) {
					t.Fatalf("%s mail metadata = %q, %q", language, item.Name, item.Description)
				}
			}
		}
		if !found {
			t.Fatalf("%s missing context.mail", language)
		}
	}
}
