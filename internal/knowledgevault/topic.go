package knowledgevault

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const WriteModeCreateTopic = "create_topic"

// CreateTopic adds a navigation page under the bound project root or an
// existing topic in that project. An empty parentID chooses the project root.
func (m *Manager) CreateTopic(ctx context.Context, projectID, parentID, slug, title string) (WriteResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.writePreconditionsLocked(); err != nil {
		return WriteResult{}, err
	}
	if slug == "" || slug != Slugify(slug) || slug == "archive" || slug == "orphans" {
		return WriteResult{}, writeError(WriteErrorValidation, "invalid topic slug; use lowercase letters, numbers, and single hyphens")
	}
	title = strings.TrimSpace(title)
	if title == "" || len([]rune(title)) > 300 || strings.ContainsAny(title, "\r\n") || forbiddenContent(title) {
		return WriteResult{}, writeError(WriteErrorValidation, "a valid topic title is required")
	}
	projectID = strings.TrimSpace(projectID)
	projectSlug := m.reader.Manifest().Projects[projectID]
	if projectSlug == "" {
		return WriteResult{}, writeError(WriteErrorProjectUnbound, "the project has no vault binding")
	}
	projectRoot := path.Join("projects", projectSlug)
	parentID = strings.TrimSpace(parentID)
	var parent IndexEntry
	var err error
	if parentID == "" {
		parent, err = m.reader.entryByPath(ctx, path.Join(projectRoot, "index.md"))
	} else {
		parent, err = m.reader.entryByID(ctx, parentID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return WriteResult{}, writeError(WriteErrorNotFound, "the parent index could not be found")
	}
	if err != nil {
		return WriteResult{}, err
	}
	if err := validateProjectDocumentForTopic(parent, projectID, projectSlug, slug); err != nil {
		return WriteResult{}, err
	}

	root, err := os.OpenRoot(m.config.VaultPath)
	if err != nil {
		return WriteResult{}, err
	}
	defer root.Close()
	if _, _, err := readTriageFile(root, parent); err != nil {
		return WriteResult{}, err
	}
	dir := path.Join(path.Dir(parent.Path), slug)
	parentDir, err := root.Open(filepath.FromSlash(path.Dir(parent.Path)))
	if err != nil {
		return WriteResult{}, err
	}
	siblings, err := parentDir.Readdirnames(-1)
	parentDir.Close()
	if err != nil {
		return WriteResult{}, err
	}
	for _, sibling := range siblings {
		if strings.EqualFold(sibling, slug) {
			return WriteResult{}, writeError(WriteErrorRevisionConflict, "the topic directory name is already in use")
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	frontmatter := Frontmatter{
		ID: "knowledge_" + randomHex(8), Title: title, Slug: slug,
		Scope: WriteScopeProject, ProjectID: parent.ProjectID, Parent: parent.ID,
		IsIndex: boolPointer(true), Type: TypeNavigation, Status: StatusVerified,
		Revision: 1, Created: now, Updated: now,
	}
	content, err := renderDocument(frontmatter, generatedIndexBlockForEntries(nil, nil, nil))
	if err != nil {
		return WriteResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return WriteResult{}, err
	}
	name := filepath.FromSlash(dir)
	if err := root.Mkdir(name, 0o755); err != nil {
		if os.IsExist(err) {
			return WriteResult{}, writeError(WriteErrorRevisionConflict, "the topic directory name is already in use")
		}
		return WriteResult{}, err
	}
	files := &documentChanges{root: root, undo: []func() error{func() error { return root.Remove(name) }}}
	files.recordIndexedPath(dir, "directory")
	target := path.Join(dir, "index.md")
	if err := files.write(target, []byte(content), nil, 0o644, false); err != nil {
		return WriteResult{}, errors.Join(err, files.rollback())
	}
	if err := m.indexDocumentChangeLocked(ctx, files, "", target); err != nil {
		return WriteResult{}, errors.Join(err, files.rollback())
	}
	m.requestAutoCommit()
	return WriteResult{
		Mode: WriteModeCreateTopic, ID: frontmatter.ID, Path: target, Scope: frontmatter.Scope,
		ProjectID: frontmatter.ProjectID, Type: frontmatter.Type, Title: title, Status: frontmatter.Status,
		Revision: 1, ContentHash: hashBytes([]byte(content)), Created: now, Updated: now,
	}, nil
}

func validateProjectDocumentForTopic(parent IndexEntry, projectID, projectSlug, slug string) error {
	if parent.Scope != WriteScopeProject || parent.ProjectID != projectID {
		return writeError(WriteErrorForbiddenScope, "the parent must be in the same knowledge library")
	}
	dir := path.Dir(parent.Path)
	if parent.Archive || path.Base(parent.Path) != "index.md" || isInboxPath(dir) {
		return writeError(WriteErrorValidation, "the parent must be a project root or topic index outside inbox")
	}
	// Validate the containing directory with the normal project path policy.
	return validateVaultWritePath(path.Join(dir, slug+".md"), WriteScopeProject, projectSlug)
}
