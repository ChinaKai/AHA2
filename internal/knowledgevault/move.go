package knowledgevault

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// MoveDocument files an active Markdown document under an existing topic page
// in the same library. An empty slug preserves the original filename.
func (m *Manager) MoveDocument(ctx context.Context, id, parentID, slug, projectID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.enabled || m.reader == nil {
		return "", ErrDisabled
	}
	if !m.runtimeWrite {
		return "", writeError(WriteErrorDisabled, "knowledge vault writes are disabled")
	}
	if !m.reader.IndexReady() || !VaultInitialized(m.config.VaultPath) {
		return "", writeError(WriteErrorUnavailable, "the knowledge vault index is not ready")
	}
	id, parentID, slug = strings.TrimSpace(id), strings.TrimSpace(parentID), strings.TrimSpace(slug)
	if id == "" || parentID == "" || IsGuideID(id) || IsGuideID(parentID) {
		return "", writeError(WriteErrorValidation, "knowledge_id and a topic index parent_id are required")
	}
	entry, err := m.reader.entryByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", writeError(WriteErrorNotFound, "the selected knowledge document could not be found")
	}
	if err != nil {
		return "", err
	}
	if entry.Archive || isSystemEntry(entry) || !strings.EqualFold(path.Ext(entry.Path), ".md") {
		return "", writeError(WriteErrorValidation, "the source must be an active knowledge document")
	}
	projectSlug := m.reader.Manifest().Projects[entry.ProjectID]
	if projectID != "" {
		if err := validateProjectDocument(entry, projectID, projectSlug); err != nil {
			return "", err
		}
		if !strings.HasPrefix(entry.Path, "projects/"+projectSlug+"/inbox/") {
			return "", writeError(WriteErrorValidation, "project moves require a document in the project's inbox")
		}
	}
	if entry.Scope == WriteScopeProject && projectSlug == "" {
		return "", writeError(WriteErrorProjectUnbound, "the source project has no vault binding")
	}
	if err := validateVaultWritePath(entry.Path, entry.Scope, projectSlug); err != nil {
		return "", err
	}
	parent, err := m.reader.entryByID(ctx, parentID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", writeError(WriteErrorNotFound, "the target topic could not be found")
	}
	if err != nil {
		return "", err
	}
	if parent.Scope != entry.Scope || parent.ProjectID != entry.ProjectID {
		return "", writeError(WriteErrorForbiddenScope, "the target topic must be in the same knowledge library")
	}
	dir := path.Dir(parent.Path)
	if parent.Archive || path.Base(parent.Path) != "index.md" || dir == prefixFromPath(entry.Path) || isInboxPath(dir) {
		return "", writeError(WriteErrorValidation, "the target must be an existing topic index outside inbox")
	}
	filename := path.Base(entry.Path)
	if slug != "" {
		if !validExplicitSlug(slug) {
			return "", writeError(WriteErrorValidation, "invalid document slug")
		}
		filename = slug + ".md"
	}
	target := path.Join(dir, filename)
	if err := validateVaultWritePath(target, entry.Scope, projectSlug); err != nil {
		return "", err
	}

	root, err := os.OpenRoot(m.config.VaultPath)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if _, _, err := readTriageFile(root, parent); err != nil {
		return "", err
	}
	raw, mode, err := readTriageFile(root, entry)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	document := ParseDocument(string(raw))
	samePath := target == entry.Path
	if samePath && document.Frontmatter.Parent == parent.ID && (slug == "" || document.Frontmatter.Slug == slug) {
		return target, nil
	}

	headerAndBody := raw
	if !document.HasFrontmatter {
		headerAndBody = append([]byte("---\n{}\n---\n"), raw...)
	}
	fields := []triageField{
		{"id", "!!str", entry.ID}, // Keep IDs inferred from the old path stable.
		{"parent", "!!str", parent.ID},
		{"updated", "!!str", time.Now().UTC().Format(time.RFC3339)},
		{"revision", "!!int", strconv.Itoa(entry.Revision + 1)},
	}
	if slug != "" {
		fields = append(fields, triageField{"slug", "!!str", slug})
	}
	updated, err := updateTriageFrontmatter(headerAndBody, fields...)
	if err != nil {
		return "", err
	}
	sourceName := filepath.FromSlash(entry.Path)
	files := &documentChanges{root: root}
	if err := files.write(target, updated, raw, mode, samePath); err != nil {
		if os.IsExist(err) {
			return "", writeError(WriteErrorRevisionConflict, "the target filename is already in use")
		}
		return "", err
	}
	if !samePath {
		if err := root.Remove(sourceName); err != nil {
			return "", errors.Join(err, files.rollback())
		}
		removeTarget := files.undo[0]
		files.undo[0] = func() error {
			if err := writeTriageFile(root, sourceName, raw, mode, false); err != nil {
				return err
			}
			return removeTarget()
		}
	}
	if err := m.indexDocumentChangeLocked(ctx, files, entry.Path, target); err != nil {
		return "", errors.Join(err, files.rollback())
	}
	m.requestAutoCommit()
	return target, nil
}

func validateProjectDocument(entry IndexEntry, projectID, projectSlug string) error {
	if entry.Scope != WriteScopeProject || entry.ProjectID != projectID || projectSlug == "" {
		return writeError(WriteErrorForbiddenScope, "the document must belong to the current project")
	}
	return validateVaultWritePath(entry.Path, entry.Scope, projectSlug)
}
