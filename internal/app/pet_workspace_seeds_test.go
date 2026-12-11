package app

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetWorkspaceSeedsCompleteLocalizedLayout(t *testing.T) {
	for _, tc := range []struct {
		language string
		headings []string
	}{
		{domain.LanguageSimplified, []string{"宠物工作区", "pet-lab", "工作项目区", "个人爱好", "宠物运维规程", "跨项目通用文档", "跨项目工具箱", "身份", "做事准则", "开放闭环", "自主议程"}},
		{domain.LanguageEnglish, []string{"Pet workspace", "pet-lab", "Work projects", "Hobbies", "Pet operating procedures", "Shared documentation", "Shared tools", "Identity", "Principles", "Open loops", "Agenda"}},
	} {
		t.Run(tc.language, func(t *testing.T) {
			fixture := newPetTaskFixtureWithEnabled(t, &stubExecutor{}, false)
			setPetWorkspaceTestLanguage(t, fixture, tc.language)
			if _, err := fixture.service.OwnerAssistant(fixture.ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.Task(fixture.ctx, petTaskID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("workspace initialization started the pet: %v", err)
			}
			root := fixture.service.petWorkspaceRoot(fixture.ctx)
			files := []string{
				"README.md", "pet-lab/README.md", "pet-lab/work/README.md", "pet-lab/hobbies/README.md",
				"pet-lab/policies/README.md", "pet-lab/docs/README.md", "pet-lab/tools/README.md",
				"core/identity.md", "core/principles.md", "core/loops.md", "core/agenda.md",
			}
			for i, relative := range files {
				if content := readPetWorkspaceTestFile(t, root, relative); !strings.HasPrefix(content, "# "+tc.headings[i]) {
					t.Errorf("%s has the wrong heading: %q", relative, content)
				}
			}
			if tc.language == domain.LanguageEnglish {
				identity := readPetWorkspaceTestFile(t, root, petCoreIdentityPath)
				for _, field := range []string{"Name", "Appearance", "Personality", "Habits"} {
					if !strings.Contains(identity, "- "+field+":\n") {
						t.Errorf("English identity seed missing the %s field: %q", field, identity)
					}
				}
			}
			assertPetWorkspaceTestTree(t, root, append(files,
				"core/", "worklog/", "pet-lab/", "pet-lab/work/", "pet-lab/hobbies/",
				"pet-lab/hobbies/project/", "pet-lab/hobbies/notes/", "pet-lab/policies/",
				"pet-lab/docs/", "pet-lab/tools/", "pet-lab/experiments/", "pet-lab/.secrets/",
			))
			info, err := os.Stat(filepath.Join(root, "pet-lab", ".secrets"))
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
				t.Fatalf(".secrets mode = %o", info.Mode().Perm())
			}
			for _, token := range []string{"PROJECT.md", "<project_id>", "<workspace_id>", "<skill-name>", "aha_project", "aha_pet_work_state"} {
				if content := readPetWorkspaceTestFile(t, root, "pet-lab/work/README.md"); !strings.Contains(content, token) {
					t.Errorf("project guide missing %q", token)
				}
			}
		})
	}
}

func TestPetWorkspaceUpgradesBothHistoricalLabGuides(t *testing.T) {
	fixture := newPetTaskFixture(t)
	root := fixture.service.petWorkspaceRoot(fixture.ctx)
	readme := "pet-lab/README.md"
	for _, tc := range []struct {
		name, content string
	}{
		{"before diary removal", petLabReadmeBeforeDiaryRemoval},
		{"after diary removal", petLabReadmeAfterDiaryRemoval},
	} {
		for _, newline := range []string{"LF", "CRLF"} {
			t.Run(tc.name+"/"+newline, func(t *testing.T) {
				legacy := "\n" + tc.content + "\n"
				language, want := domain.LanguageSimplified, "## 整理旧目录"
				if newline == "CRLF" {
					legacy = strings.ReplaceAll(legacy, "\n", "\r\n")
					language, want = domain.LanguageEnglish, "## Tidying an existing lab"
				}
				setPetWorkspaceTestLanguage(t, fixture, language)
				writePetWorkspaceTestFile(t, root, readme, legacy)
				if _, err := fixture.service.PetCoreDocuments(fixture.ctx); err != nil {
					t.Fatal(err)
				}
				if content := readPetWorkspaceTestFile(t, root, readme); !strings.Contains(content, want) {
					t.Fatalf("legacy guide was not upgraded to %s: %q", language, content)
				}
			})
		}
	}
}

func TestPetWorkspaceUpgradeAndLanguageSwitchPreserveUserFiles(t *testing.T) {
	fixture := newPetTaskFixtureWithEnabled(t, &stubExecutor{}, false)
	setPetWorkspaceTestLanguage(t, fixture, domain.LanguageSimplified)
	root := fixture.service.petWorkspaceRoot(fixture.ctx)
	original := map[string]string{
		"README.md":                "# 我的工作区\r\n",
		"pet-lab/README.md":        strings.Replace(petLabReadmeBeforeDiaryRemoval, "工作区之外", "本目录之外", 1),
		"pet-lab/work/README.md":   "# 我的项目指南\n",
		"pet-lab/old-note.md":      "Old note",
		"pet-lab/old-dir/file.md":  "Old artifact",
		"pet-lab/docs/old-note.md": "Shared note",
		"core/identity.md":         "# Identity\r\nExisting identity\r\n",
		"core/principles.md":       "# Existing principles\n",
		"core/loops.md":            "",
		"core/agenda.md":           "# 旧议程\r\n- next | 项目 | 下一步 | 验收 | 否\r\n",
		"worklog/2026-01-01.md":    "Worklog\r\n",
	}
	for relative, content := range original {
		writePetWorkspaceTestFile(t, root, relative, content)
	}
	if err := fixture.service.EnsurePetProject(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	guides := []struct{ path, heading string }{
		{"pet-lab/hobbies/README.md", "# Hobbies"},
		{"pet-lab/policies/README.md", "# Pet operating procedures"},
		{"pet-lab/docs/README.md", "# Shared documentation"},
		{"pet-lab/tools/README.md", "# Shared tools"},
	}
	initialGuides := make(map[string]string)
	for _, guide := range guides {
		initialGuides[guide.path] = readPetWorkspaceTestFile(t, root, guide.path)
	}
	// Simulate a text editor changing the line endings of a generated guide.
	writePetWorkspaceTestFile(t, root, guides[0].path, strings.ReplaceAll(initialGuides[guides[0].path], "\n", "\r\n"))
	// A different Service with the same persisted data exercises the warm catalog after restart.
	restarted := &Service{store: fixture.database, now: fixture.service.now}
	for _, language := range []string{domain.LanguageSimplified, domain.LanguageEnglish, domain.LanguageSimplified} {
		setPetWorkspaceTestLanguage(t, fixture, language)
		if err := restarted.EnsurePetProject(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		for relative, want := range original {
			if got := readPetWorkspaceTestFile(t, root, relative); got != want {
				t.Errorf("%s was changed in %s: %q want %q", relative, language, got, want)
			}
		}
		for _, guide := range guides {
			got := readPetWorkspaceTestFile(t, root, guide.path)
			if language == domain.LanguageEnglish && !strings.HasPrefix(got, guide.heading) {
				t.Errorf("%s did not switch to English: %q", guide.path, got)
			}
			if language == domain.LanguageSimplified && normalizePetWorkspaceGuide(got) != normalizePetWorkspaceGuide(initialGuides[guide.path]) {
				t.Errorf("%s did not retain or return to Chinese: %q", guide.path, got)
			}
		}
	}
	assertPetWorkspaceTestTree(t, root, []string{
		"README.md", "core/", "core/identity.md", "core/principles.md", "core/loops.md", "core/agenda.md",
		"worklog/", "worklog/2026-01-01.md", "pet-lab/", "pet-lab/README.md", "pet-lab/work/", "pet-lab/work/README.md",
		"pet-lab/hobbies/", "pet-lab/hobbies/README.md", "pet-lab/hobbies/project/", "pet-lab/hobbies/notes/",
		"pet-lab/policies/", "pet-lab/policies/README.md", "pet-lab/docs/", "pet-lab/docs/README.md", "pet-lab/docs/old-note.md",
		"pet-lab/tools/", "pet-lab/tools/README.md", "pet-lab/experiments/", "pet-lab/.secrets/",
		"pet-lab/old-note.md", "pet-lab/old-dir/", "pet-lab/old-dir/file.md",
	})
}

func TestPetWorkspaceLeavesConflictingLegacyPathsInPlace(t *testing.T) {
	fixture := newPetTaskFixture(t)
	root := fixture.service.petWorkspaceRoot(fixture.ctx)
	writePetWorkspaceTestFile(t, root, "pet-lab/work", "Legacy file at a new directory path")
	outside := t.TempDir()
	writePetWorkspaceTestFile(t, outside, "README.md", petLabReadmeBeforeDiaryRemoval)
	link := filepath.Join(root, "pet-lab", "README.md")
	linkErr := os.Symlink(filepath.Join(outside, "README.md"), link)
	if linkErr != nil && runtime.GOOS != "windows" {
		t.Fatal(linkErr)
	}
	if err := fixture.service.ensurePetWorkspaceFiles(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if got := readPetWorkspaceTestFile(t, outside, "README.md"); got != petLabReadmeBeforeDiaryRemoval {
		t.Fatal("initializer followed the lab guide symlink")
	}
	if linkErr == nil {
		info, err := os.Lstat(link)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("initializer replaced the lab guide symlink: mode %v", info.Mode())
		}
	}
	if got := readPetWorkspaceTestFile(t, root, "pet-lab/work"); got != "Legacy file at a new directory path" {
		t.Fatal("initializer replaced the legacy file")
	}
	readPetWorkspaceTestFile(t, root, "pet-lab/tools/README.md")
}

func TestPetWorkspaceReadOnlyGuideDoesNotBlockCoreDocuments(t *testing.T) {
	fixture := newPetTaskFixture(t)
	setPetWorkspaceTestLanguage(t, fixture, domain.LanguageEnglish)
	root := fixture.service.petWorkspaceRoot(fixture.ctx)
	const guide = "pet-lab/work/README.md"
	original, err := petWorkspaceGuidesFS.ReadFile("pet_workspace_templates/zh-CN/" + guide)
	if err != nil {
		t.Fatal(err)
	}
	writePetWorkspaceTestFile(t, root, guide, string(original))
	directory := filepath.Dir(filepath.Join(root, guide))
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(directory, 0o700); err != nil {
			t.Error(err)
		}
	})
	if err := seedPetWorkspaceGuide(root, guide, true); err == nil {
		t.Skip("filesystem allows replacing a guide in a directory with mode 0500")
	} else if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("expected the guide replacement to fail with permission denied, got %v", err)
	}

	documents, err := fixture.service.PetCoreDocuments(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(documents) != 4 {
		t.Fatalf("got %d core documents, want 4", len(documents))
	}
	if agenda := fixture.service.PetAgenda(fixture.ctx); agenda != strings.TrimSpace(petCoreAgendaSeedEnglish) {
		t.Errorf("agenda unavailable after a guide refresh failed: %q", agenda)
	}
	if loops := fixture.service.PetOpenLoops(fixture.ctx); loops != strings.TrimSpace(petCoreLoopsSeedEnglish) {
		t.Errorf("open loops unavailable after a guide refresh failed: %q", loops)
	}
	if content := readPetWorkspaceTestFile(t, root, guide); content != string(original) {
		t.Errorf("read-only guide was changed: %q", content)
	}
	if content := readPetWorkspaceTestFile(t, root, "pet-lab/tools/README.md"); !strings.HasPrefix(content, "# Shared tools") {
		t.Errorf("later guides were skipped after a guide refresh failed: %q", content)
	}
}

func TestPetWorkbenchFileReplacementKeepsConcurrentEdit(t *testing.T) {
	root := t.TempDir()
	const name = "README.md"
	const edited = "# Owner edited the guide\n"
	writePetWorkspaceTestFile(t, root, name, "# Old template\n")

	if err := replacePetWorkbenchFile(root, name, "# New template\n", func() (bool, error) {
		return false, os.WriteFile(filepath.Join(root, name), []byte(edited), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	if got := readPetWorkspaceTestFile(t, root, name); got != edited {
		t.Errorf("replacement discarded the concurrent edit: %q", got)
	}
	assertPetWorkspaceTestTree(t, root, []string{name})
}

func TestPetCoreSeedsHaveNoLedgerItems(t *testing.T) {
	for _, seed := range []string{petCoreLoopsSeed, petCoreLoopsSeedEnglish, petCoreAgendaSeed, petCoreAgendaSeedEnglish} {
		if entries := parsePetLedgerRows(seed, true); len(entries) != 0 {
			t.Errorf("seed contains apparent ledger items: %+v", entries)
		}
	}
	for _, seed := range []string{petCoreAgendaSeed, petCoreAgendaSeedEnglish} {
		if strings.Count(seed, "\n- ") != 2 || !strings.Contains(seed, "next/in_progress/waiting") ||
			!strings.Contains(seed, "worklog") || strings.Contains(seed, "owner_decision") ||
			strings.Contains(seed, "pet_request_approval") || strings.Contains(seed, "review_decision") {
			t.Errorf("agenda seed should only explain its purpose, row format, and cleanup: %q", seed)
		}
	}
}

func setPetWorkspaceTestLanguage(t *testing.T, fixture *petTaskFixture, language string) {
	t.Helper()
	if _, err := fixture.database.UpdateGeneralSettings(fixture.ctx, domain.GeneralSettings{Language: language}); err != nil {
		t.Fatal(err)
	}
}

func writePetWorkspaceTestFile(t *testing.T, root, relative, content string) {
	t.Helper()
	target := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readPetWorkspaceTestFile(t *testing.T, root, relative string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, relative))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertPetWorkspaceTestTree(t *testing.T, root string, want []string) {
	t.Helper()
	var got []string
	if err := fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		if entry.IsDir() {
			path += "/"
		}
		got = append(got, path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("workspace tree = %v, want %v", got, want)
	}
}
