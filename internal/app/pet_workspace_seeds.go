package app

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

//go:embed pet_workspace_templates
var petWorkspaceGuidesFS embed.FS

const (
	petCoreIdentitySeed = `# 身份

- 名字：
- 形象：
- 性格：
- 习惯：
`
	petCoreIdentitySeedEnglish = `# Identity

- Name:
- Appearance:
- Personality:
- Habits:
`
	petCorePrinciplesSeed = `# 做事准则

-
`
	petCorePrinciplesSeedEnglish = `# Principles

-
`
	petCoreLoopsSeed = `# 开放闭环

- 每项占一行，格式为 状态 | 事项 | 下一步 | 关闭条件。活跃项的 self、open、next 状态可自主唤醒。
- 只记录未闭环事项。闭环后删除条目，需要留痕时写入当天的 worklog。
`
	petCoreLoopsSeedEnglish = `# Open loops

- Use one line per item in the format Status | Item | Next step | Closing condition. Active items with status self, open, or next can trigger an autonomous wake.
- Keep open items here. After closing an item, remove it and record the outcome in today's worklog if needed.
`
	petCoreAgendaSeed = `# 自主议程

只记录宠物能自主推进的事项。

- 每项占一行，格式为 状态（next/in_progress/waiting，仅 next 可自主唤醒）| 目标 | 下一步 | 验收标准 | 是否需要 owner 决策
- 闭环后删除条目，并把结果写入当天的 worklog。
`
	petCoreAgendaSeedEnglish = `# Agenda

Keep items the pet can advance autonomously.

- Use one line per item in the format Status (next/in_progress/waiting, only next can trigger an autonomous wake) | Goal | Next step | Acceptance criteria | Owner decision needed
- After closing an item, remove it and record the outcome in today's worklog.
`

	// These are the two shipped lab guides. Keep their text for upgrade matching.
	petLabReadmeBeforeDiaryRemoval = `# 宠物实验室

- 这里可以直接写脚本、原型和临时文件，也可以运行它们。
- 只在此目录内直接写；core/、diary/、worklog/ 仍用宠物工具。
- 不要写工作区之外；不要在这里保存凭据或秘密。
`
	petLabReadmeAfterDiaryRemoval = `# 宠物实验室

- 这里可以直接写脚本、原型和临时文件，也可以运行它们。
- 只在此目录内直接写；core/、worklog/ 仍用宠物工具。
- 不要写工作区之外；不要在这里保存凭据或秘密。
`
)

// ensurePetWorkspaceFiles prepares the control plane's workspace. Core files
// are created once. Guide refreshes are best-effort and only replace
// unmodified, built-in guides.
func (s *Service) ensurePetWorkspaceFiles(ctx context.Context) error {
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return nil
	}

	s.petWorkbenchFilesMu.Lock()
	defer s.petWorkbenchFilesMu.Unlock()
	english := s.petUsesEnglish(ctx)

	dirs := map[string]bool{".": true}
	for _, relative := range []string{
		"core", "worklog", petLabDir,
		"pet-lab/work", "pet-lab/hobbies", "pet-lab/hobbies/project", "pet-lab/hobbies/notes",
		"pet-lab/policies", "pet-lab/docs", "pet-lab/tools", "pet-lab/experiments", "pet-lab/.secrets",
	} {
		if !dirs[path.Dir(relative)] {
			continue
		}
		target := filepath.Join(root, relative)
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			err = os.MkdirAll(target, 0o700)
			dirs[relative] = err == nil
		} else if err == nil {
			// Leave conflicting legacy files and symlinked directories in place.
			dirs[relative] = info.IsDir()
		}
		if err != nil {
			if relative == "core" || relative == "worklog" {
				return err
			}
			log.Printf("prepare pet workspace directory %s: %v", relative, err)
		}
	}

	if dirs["core"] {
		if err := s.seedPetCoreFiles(ctx, root, english); err != nil {
			return err
		}
	}
	for _, relative := range []string{
		"README.md", "pet-lab/README.md", "pet-lab/work/README.md", "pet-lab/hobbies/README.md",
		"pet-lab/policies/README.md", "pet-lab/docs/README.md", "pet-lab/tools/README.md",
	} {
		if dirs[path.Dir(relative)] {
			if err := seedPetWorkspaceGuide(root, relative, english); err != nil {
				log.Printf("prepare pet workspace guide %s: %v", relative, err)
			}
		}
	}
	return nil
}

func (s *Service) seedPetCoreFiles(ctx context.Context, root string, english bool) error {
	var assistant *domain.OwnerAssistant
	for _, seed := range []struct {
		path, zh, en string
	}{
		{petCoreIdentityPath, petCoreIdentitySeed, petCoreIdentitySeedEnglish},
		{petCorePrinciplesPath, petCorePrinciplesSeed, petCorePrinciplesSeedEnglish},
		{petCoreLoopsPath, petCoreLoopsSeed, petCoreLoopsSeedEnglish},
		{petCoreAgendaPath, petCoreAgendaSeed, petCoreAgendaSeedEnglish},
	} {
		target := filepath.Join(root, seed.path)
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			continue
		}

		content := seed.zh
		if english {
			content = seed.en
		}
		if seed.path == petCoreIdentityPath || seed.path == petCorePrinciplesPath {
			if assistant == nil {
				stored, err := s.petAssistant(ctx)
				if err != nil {
					return err
				}
				assistant = &stored
			}
			body := assistant.PetIdentity
			if seed.path == petCorePrinciplesPath {
				body = assistant.PetPrinciples
			}
			heading, _, _ := strings.Cut(content, "\n")
			if legacy := petCoreDocument(strings.TrimPrefix(heading, "# "), body); legacy != "" {
				content = legacy
			}
		}
		if err := createPetWorkspaceFile(target, content); err != nil {
			return err
		}
	}
	return nil
}

func seedPetWorkspaceGuide(root, relative string, english bool) error {
	zh, err := petWorkspaceGuidesFS.ReadFile("pet_workspace_templates/zh-CN/" + relative)
	if err != nil {
		return err
	}
	en, err := petWorkspaceGuidesFS.ReadFile("pet_workspace_templates/en/" + relative)
	if err != nil {
		return err
	}
	content := string(zh)
	if english {
		content = string(en)
	}
	target := filepath.Join(root, relative)
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return createPetWorkspaceFile(target, content)
	}
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	normalized := normalizePetWorkspaceGuide(string(raw))
	if normalized == normalizePetWorkspaceGuide(content) {
		return nil
	}
	generated := normalized == normalizePetWorkspaceGuide(string(zh)) || normalized == normalizePetWorkspaceGuide(string(en))
	if relative == "pet-lab/README.md" {
		generated = generated || normalized == normalizePetWorkspaceGuide(petLabReadmeBeforeDiaryRemoval) ||
			normalized == normalizePetWorkspaceGuide(petLabReadmeAfterDiaryRemoval)
	}
	if !generated {
		return nil
	}
	return replacePetWorkbenchFile(filepath.Dir(target), filepath.Base(target), content, func() (bool, error) {
		// Check again after staging the replacement in case the pet or owner
		// edited the guide on disk while it was being prepared.
		current, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil || !os.SameFile(info, current) {
			return false, err
		}
		data, err := os.ReadFile(target)
		return string(data) == string(raw), err
	})
}

func normalizePetWorkspaceGuide(content string) string {
	return strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
}

func createPetWorkspaceFile(target, content string) error {
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(content)
	if writeErr == nil {
		return file.Close()
	}
	// Leave the path retryable after a partial write. Only remove the file
	// this call created, in case an editor already replaced it.
	created, statErr := file.Stat()
	closeErr := file.Close()
	current, lookupErr := os.Lstat(target)
	if statErr == nil && lookupErr == nil && os.SameFile(created, current) {
		writeErr = errors.Join(writeErr, os.Remove(target))
	}
	return fmt.Errorf("seed %s: %w", target, errors.Join(writeErr, closeErr))
}
