package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	petCoreIdentityPath   = "core/identity.md"
	petCorePrinciplesPath = "core/principles.md"
	petCoreLoopsPath      = "core/loops.md"
	petCoreAgendaPath     = "core/agenda.md"
	petLabDir             = "pet-lab"

	// The loops and agenda ledgers are injected into every wake-up, unlike the
	// worklog. Keep them bounded so a long-lived pet cannot silently
	// crowd out the rest of its context; the pet compacts them by deleting
	// resolved items.
	petCoreLoopsMaxBytes  = 16 * 1024
	petCoreLoopsSoftBytes = 8 * 1024
	petCoreLoopsSoftItems = 20
	petCoreAgendaMaxBytes = 16 * 1024
)

// petWorkspaceRoot is the control plane's authoritative memory directory.
// The selected execution Workspace may live on a different host.
func (s *Service) petWorkspaceRoot(ctx context.Context) string {
	if s == nil || s.store == nil {
		return ""
	}
	if workspace, err := s.store.Workspace(ctx, petWorkspaceID); err == nil && strings.TrimSpace(workspace.RootPath) != "" {
		return workspace.RootPath
	}
	return filepath.Join(s.store.DataDir(), "pet-workspace")
}

type PetWorkspaceDocument struct {
	Name    string           `json:"name"`
	Content string           `json:"content"`
	Ledger  *PetLedgerSource `json:"ledger,omitempty"`
}

// PetCoreDocuments returns the pet-owned identity and principles files for the
// workbench. Missing files are seeded first, then read; the pet remains the only
// writer after that.
func (s *Service) PetCoreDocuments(ctx context.Context) ([]PetWorkspaceDocument, error) {
	if err := s.ensurePetWorkspaceFiles(ctx); err != nil {
		return nil, err
	}
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return []PetWorkspaceDocument{}, nil
	}
	items := []PetWorkspaceDocument{}
	for _, relative := range []string{petCoreIdentityPath, petCorePrinciplesPath, petCoreLoopsPath, petCoreAgendaPath, petCoreChangesPath} {
		data, err := os.ReadFile(filepath.Join(root, relative))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		item := PetWorkspaceDocument{Name: filepath.Base(relative), Content: string(data)}
		if relative == petCoreLoopsPath || relative == petCoreAgendaPath {
			item.Ledger = petLedgerSource(item.Content)
		}
		items = append(items, item)
	}
	return items, nil
}

// PetOpenLoops returns the pet's durable open-loop ledger. It is injected into
// aha_pet_work_state so commitments survive context compaction and several
// wake-ups without the pet having to remember them. Archived sections stay on
// disk for the owner, but are deliberately left out of the prompt.
func (s *Service) PetOpenLoops(ctx context.Context) string {
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return ""
	}
	if err := s.ensurePetWorkspaceFiles(ctx); err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(root, petCoreLoopsPath))
	if err != nil {
		return ""
	}
	return activePetLoops(string(data))
}

// PetAgenda returns the pet's initiative queue. Its next rows can wake the pet,
// as can active self, open and next rows in the open-loop ledger.
func (s *Service) PetAgenda(ctx context.Context) string {
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return ""
	}
	if err := s.ensurePetWorkspaceFiles(ctx); err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(root, petCoreAgendaPath))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (s *Service) petAgendaPath(ctx context.Context) string {
	return s.petCorePath(ctx, petCoreAgendaPath)
}

func (s *Service) petCorePath(ctx context.Context, relative string) string {
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return relative
	}
	return filepath.Join(root, relative)
}

// activePetLoops drops a trailing archived section (## 已关闭, ## Closed, ...)
// while keeping later sections such as 备注. Without this, moving resolved
// items to an archive made the file grow forever and every wake-up paid for the
// whole history.
func activePetLoops(content string) string {
	lines := strings.Split(content, "\n")
	kept := make([]string, 0, len(lines))
	skipLevel := 0
	for _, line := range lines {
		level, title := petMarkdownHeading(line)
		if skipLevel > 0 {
			if level == 0 || level > skipLevel {
				continue
			}
			skipLevel = 0
		}
		if level == 2 && isPetClosedLoopsHeading(title) {
			skipLevel = level
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func petMarkdownHeading(line string) (int, string) {
	trimmed := strings.TrimSpace(line)
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 6 {
		return 0, ""
	}
	return level, strings.ToLower(strings.TrimSpace(trimmed[level:]))
}

func isPetClosedLoopsHeading(title string) bool {
	for _, prefix := range []string{"已关闭", "已闭环", "closed", "archive", "archived"} {
		if strings.HasPrefix(title, prefix) {
			return true
		}
	}
	return false
}

// petLoopsNote warns the pet when the active ledger is getting large. The hard
// limit prevents writes, so this soft note is the chance to compact first.
func petLoopsNote(loops string) string {
	return petLedgerNote("开放闭环", petCoreLoopsPath, loops, petCoreLoopsSoftBytes, petCoreLoopsSoftItems)
}

func petAgendaNote(agenda string) string {
	return petLedgerNote("自主议程", petCoreAgendaPath, agenda, petCoreLoopsSoftBytes, petCoreLoopsSoftItems)
}

func petLedgerNote(label, path, content string, softBytes, softItems int) string {
	if content == "" {
		return ""
	}
	items := 0
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			items++
		}
	}
	if len(content) <= softBytes && items <= softItems {
		return ""
	}
	return fmt.Sprintf("%s偏多（%d 条 / %d 字节）。请先用 pet_update_core 压缩 %s：删除已关闭项并把留痕写入当天 worklog，只保留尚未闭环的事项。", label, items, len(content), path)
}

// petCoreDocument migrates a legacy stored identity/principles value into the
// markdown file format. Empty values fall back to the minimal seed.
func petCoreDocument(title, body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	if strings.HasPrefix(body, "#") {
		return body + "\n"
	}
	return "# " + title + "\n\n" + body + "\n"
}

func petExecutionPath(workspace domain.Workspace, workDir string, parts ...string) string {
	if workspace.Transport == "native" {
		return filepath.Join(append([]string{workDir}, parts...)...)
	}
	return workspacepkg.JoinRemotePath(workspace, workDir, parts...)
}

// petCoreSnapshotPaths is shared by the Turn prompt and work-state readback.
func petCoreSnapshotPaths(memoryRoot string, workspace domain.Workspace, workDir, agentID string) (PetCorePaths, bool) {
	if workspace.Transport == "native" && filepath.Clean(workDir) == filepath.Clean(memoryRoot) {
		return PetCorePaths{}, false
	}
	path := func(relative string) string {
		return petExecutionPath(workspace, workDir, ".aha2-context", petTaskID, agentID, relative)
	}
	return PetCorePaths{
		Identity: path(petCoreIdentityPath), Principles: path(petCorePrinciplesPath),
		Loops: path(petCoreLoopsPath), Agenda: path(petCoreAgendaPath),
	}, true
}

// petTurnCore uses one read for both the digest and the remote files so the
// prompt always describes the snapshot it was paired with.
func (s *Service) petTurnCore(ctx context.Context, workspace domain.Workspace, workDir, agentID string, english bool) (string, map[string]string, error) {
	root := s.petWorkspaceRoot(ctx)
	digest, files := readPetCoreDigest(root, english)
	paths, remote := petCoreSnapshotPaths(root, workspace, workDir, agentID)
	if !remote {
		return petCoreDigestPrompt(digest, english), nil, nil
	}
	labPath := petExecutionPath(workspace, workDir, petLabDir)
	if workspace.Transport == "native" {
		if err := os.MkdirAll(labPath, 0o700); err != nil {
			return "", nil, err
		}
	} else if err := workspacepkg.EnsureRemoteDirectory(ctx, workspacepkg.RunnerFor(workspace), labPath); err != nil {
		return "", nil, err
	}
	digest.Paths = paths
	snapshot := map[string]string{
		paths.Identity: files[petCoreIdentityPath], paths.Principles: files[petCorePrinciplesPath],
		paths.Loops: files[petCoreLoopsPath], paths.Agenda: files[petCoreAgendaPath],
	}
	note := "以下路径是本轮的只读快照。使用 pet_update_core 和 pet_write_worklog 写回 AHA2 控制面。"
	if english {
		note = "These paths are read-only snapshots for this Turn. Use pet_update_core and pet_write_worklog to write back to the AHA2 control plane."
	}
	return note + "\n" + petCoreDigestPrompt(digest, english), snapshot, nil
}
