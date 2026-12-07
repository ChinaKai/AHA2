package knowledgevault

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// documentChanges tracks the filesystem work that accompanies one SQLite
// transaction. Roll back in reverse order so pages are removed before dirs.
type documentChanges struct {
	root         *os.Root
	undo         []func() error
	indexedPaths map[string]string
}

func (m *Manager) indexAgentDocumentWriteLocked(ctx context.Context, oldPath, newPath string) error {
	root, err := os.OpenRoot(m.config.VaultPath)
	if err != nil {
		return err
	}
	defer root.Close()
	files := &documentChanges{root: root}
	if err := m.indexDocumentChangeLocked(ctx, files, oldPath, newPath); err != nil {
		return errors.Join(err, files.rollback())
	}
	return nil
}

func (c *documentChanges) rollback() error {
	for i := len(c.undo) - 1; i >= 0; i-- {
		if err := c.undo[i](); err != nil {
			return fmt.Errorf("restore vault files: %w", err)
		}
	}
	return nil
}

func (c *documentChanges) mkdir(dir string) error {
	if dir == "." {
		return nil
	}
	if err := c.mkdir(path.Dir(dir)); err != nil {
		return err
	}
	name := filepath.FromSlash(dir)
	info, err := c.root.Lstat(name)
	if err == nil {
		if !info.IsDir() {
			return writeError(WriteErrorValidation, "document directories must not be symbolic links or regular files")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if err := c.root.Mkdir(name, 0o755); err != nil {
		return err
	}
	c.undo = append(c.undo, func() error { return c.root.Remove(name) })
	c.recordIndexedPath(dir, "directory")
	return nil
}

func (c *documentChanges) read(relative string) ([]byte, os.FileMode, error) {
	name := filepath.FromSlash(relative)
	if err := checkTriageDirectories(c.root, filepath.Dir(name)); err != nil {
		return nil, 0, err
	}
	info, err := c.root.Lstat(name)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, writeError(WriteErrorValidation, "document pages must be regular files")
	}
	raw, err := c.root.ReadFile(name)
	return raw, info.Mode().Perm(), err
}

func (c *documentChanges) write(relative string, next, previous []byte, mode os.FileMode, exists bool) error {
	if exists && bytes.Equal(next, previous) {
		return nil
	}
	name := filepath.FromSlash(relative)
	if err := writeTriageFile(c.root, name, next, mode, exists); err != nil {
		return err
	}
	c.undo = append(c.undo, func() error {
		if !exists {
			return c.root.Remove(name)
		}
		return writeTriageFile(c.root, name, previous, mode, true)
	})
	c.recordIndexedPath(relative, hashBytes(next))
	return nil
}

func (c *documentChanges) recordIndexedPath(relative, state string) {
	if c.indexedPaths == nil {
		c.indexedPaths = map[string]string{}
	}
	c.indexedPaths[relative] = state
}

// indexDocumentChangeLocked projects the changed Markdown and directory pages
// in one transaction. The existing Reader stays open and sees the committed
// rows through SQLite. The caller owns the filesystem rollback on any error.
func (m *Manager) indexDocumentChangeLocked(ctx context.Context, files *documentChanges, oldPath, newPath string) error {
	m.autoIndexGeneration++
	if m.writeHook != nil {
		if err := m.writeHook(); err != nil {
			return fmt.Errorf("knowledge write hook failed: %w", err)
		}
	}
	db, err := openIndexDatabase(m.config.IndexPath)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	manifest := m.reader.Manifest()
	projects, archives := reverseSlugMap(manifest.Projects), reverseSlugMap(manifest.Archives)
	documentArchives := map[string]string{}
	archivePages := []string{}
	if oldPath != newPath && strings.HasPrefix(newPath, "archive/") {
		archivePages, err = prepareArchivePages(files, m.config.VaultPath, &manifest, newPath, documentArchives)
		if err != nil {
			return err
		}
		archives = reverseSlugMap(manifest.Archives)
	}
	touchedDirs := map[string]bool{path.Dir(newPath): true}
	pathChanges := map[string]bool{}
	var oldID string
	if oldPath != "" {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM entries WHERE path=?`, oldPath).Scan(&oldID); err != nil {
			return err
		}
		if oldPath != newPath {
			// The first file with a duplicate ID owns that ID on full rebuild.
			// Moving it could change the ordering and transfer the identity.
			var duplicate bool
			warning := fmt.Sprintf("duplicate id %q also used by %s;", oldID, oldPath)
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM warnings WHERE instr(message,?)>0)`, warning).Scan(&duplicate); err != nil {
				return err
			}
			if duplicate {
				return writeError(WriteErrorRevisionConflict, "resolve the duplicate document ID before changing its path")
			}
		}
		if err := removeProjectedDocument(ctx, tx, oldID, oldPath); err != nil {
			return err
		}
		touchedDirs[path.Dir(oldPath)] = true
		if oldPath != newPath {
			pathChanges[linkBasename(oldPath)] = true
		}
	}
	records := make([]*scannedRecord, 0, 1+len(archivePages))
	for _, relative := range append(archivePages, newPath) {
		raw, _, err := files.read(relative)
		if err != nil {
			return err
		}
		parsed := ParseDocument(string(raw))
		record := buildScannedRecord(relative, string(raw), parsed, projects, archives, documentArchives)
		if relative == newPath {
			files.recordIndexedPath(relative, record.entry.ContentHash)
		}
		var priorID, priorHash string
		err = tx.QueryRowContext(ctx, `SELECT id,content_hash FROM entries WHERE path=?`, relative).Scan(&priorID, &priorHash)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if relative != oldPath {
				pathChanges[linkBasename(relative)] = true
			}
		case err != nil:
			return err
		case priorHash == record.entry.ContentHash:
			continue
		default:
			if err := removeProjectedDocument(ctx, tx, priorID, relative); err != nil {
				return err
			}
		}
		if relative == oldPath && oldID == record.entry.ID+"-"+shortID(relative) {
			record.entry.ID = oldID
			var originalPath string
			if err := tx.QueryRowContext(ctx, `SELECT path FROM entries WHERE id=?`, strings.TrimSpace(parsed.Frontmatter.ID)).Scan(&originalPath); err != nil {
				return err
			}
			record.warnings = append(record.warnings, fmt.Sprintf("duplicate id %q also used by %s; deterministic suffix applied", strings.TrimSpace(parsed.Frontmatter.ID), originalPath))
		}
		if err := insertScannedEntry(ctx, tx, record); err != nil {
			return err
		}
		records = append(records, record)
		if isIndexDocumentPath(relative) {
			touchedDirs[path.Dir(relative)] = true
			touchedDirs[path.Dir(path.Dir(relative))] = true
		}
	}
	for _, record := range records {
		if err := updateProjectedParent(ctx, tx, record.entry.ID, record.entry.Path, record.entry.ParentID); err != nil {
			return err
		}
	}
	if oldID != "" {
		if err := repairFormerParent(ctx, tx, oldID); err != nil {
			return err
		}
	}
	for dir := range touchedDirs {
		if err := refreshLocalNavigation(ctx, tx, files, dir); err != nil {
			return err
		}
	}
	if err := updateProjectedLinks(ctx, tx, records, pathChanges); err != nil {
		return err
	}
	if oldPath != newPath {
		if _, err := tx.ExecContext(ctx, `UPDATE meta SET value=(SELECT count(*) FROM entries) WHERE key='entries'`); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if _, changed := files.indexedPaths[manifestFileName]; changed {
		// Keep readers' manifest snapshots immutable, and share the existing
		// SQLite reader and Git cache with the new view.
		reader := *m.reader
		reader.manifest = manifest
		m.reader = &reader
	}
	if m.autoIndexedPaths != nil {
		if oldPath != "" && oldPath != newPath {
			files.recordIndexedPath(oldPath, "")
		}
		maps.Copy(m.autoIndexedPaths, files.indexedPaths)
	}
	return nil
}

func removeProjectedDocument(ctx context.Context, tx *sql.Tx, id, relative string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM links WHERE source_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM warnings WHERE path=?`, relative); err != nil {
		return err
	}
	// Foreign keys remove the old tag rows.
	_, err := tx.ExecContext(ctx, `DELETE FROM entries WHERE id=?`, id)
	return err
}

func updateProjectedParent(ctx context.Context, tx *sql.Tx, id, relative, explicit string) error {
	parent := ""
	if explicit != "" {
		err := tx.QueryRowContext(ctx, `SELECT id FROM entries WHERE id=?`, explicit).Scan(&parent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if parent == "" && !isRootIndexPath(relative) {
		directory := path.Dir(relative)
		if path.Base(relative) == "index.md" || path.Base(directory) == "inbox" {
			directory = path.Dir(directory)
		}
		for _, dir := range []string{directory, prefixFromPath(relative)} {
			err := tx.QueryRowContext(ctx, `SELECT id FROM entries WHERE path=?`, path.Join(dir, "index.md")).Scan(&parent)
			if err == nil {
				break
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE entries SET parent_id=? WHERE id=? AND parent_id<>?`, parent, id, parent)
	return err
}

func repairFormerParent(ctx context.Context, tx *sql.Tx, oldID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,path FROM entries WHERE parent_id=? AND NOT EXISTS (SELECT 1 FROM entries WHERE id=?)`, oldID, oldID)
	if err != nil {
		return err
	}
	var children []IndexEntry
	for rows.Next() {
		var child IndexEntry
		if err := rows.Scan(&child.ID, &child.Path); err != nil {
			rows.Close()
			return err
		}
		children = append(children, child)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, child := range children {
		if err := updateProjectedParent(ctx, tx, child.ID, child.Path, ""); err != nil {
			return err
		}
	}
	return nil
}

func linkBasename(target string) string {
	name := strings.ToLower(path.Base(target))
	if !strings.HasSuffix(name, ".md") {
		name += ".md"
	}
	return name
}

func updateProjectedLinks(ctx context.Context, tx *sql.Tx, records []*scannedRecord, pathChanges map[string]bool) error {
	var affected []string
	if len(pathChanges) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT target FROM links`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var target string
			if err := rows.Scan(&target); err != nil {
				rows.Close()
				return err
			}
			if pathChanges[linkBasename(target)] {
				affected = append(affected, target)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
	}
	if len(affected) == 0 && !slices.ContainsFunc(records, func(r *scannedRecord) bool { return len(r.links) > 0 }) {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT path FROM entries`)
	if err != nil {
		return err
	}
	paths := map[string]*scannedRecord{}
	for rows.Next() {
		var relative string
		if err := rows.Scan(&relative); err != nil {
			rows.Close()
			return err
		}
		paths[relative] = nil
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, target := range affected {
		if _, err := tx.ExecContext(ctx, `UPDATE links SET target_path=? WHERE target=?`, resolveLinkTarget(target, paths), target); err != nil {
			return err
		}
	}
	for _, record := range records {
		for _, target := range record.links {
			if _, err := tx.ExecContext(ctx, `INSERT INTO links(source_id,target,target_path,kind) VALUES(?,?,?,'wikilink')`, record.entry.ID, target, resolveLinkTarget(target, paths)); err != nil {
				return err
			}
		}
	}
	return nil
}

func prepareArchivePages(files *documentChanges, vaultPath string, manifest *Manifest, target string, bindings map[string]string) ([]string, error) {
	prefix := prefixFromPath(target)
	dir := path.Dir(target)
	rootIndex := path.Join(prefix, "index.md")
	raw, _, err := files.read(rootIndex)
	if err != nil {
		return nil, err
	}
	if binding := ParseDocument(string(raw)).Frontmatter; binding.DocArchive {
		bindings[prefix] = binding.ProjectID
		if manifest.Archives[binding.ProjectID] == strings.TrimPrefix(prefix, "archive/") {
			if err := removeLegacyArchiveBinding(files, vaultPath, manifest, binding.ProjectID); err != nil {
				return nil, err
			}
		}
	}
	projects, archives := reverseSlugMap(manifest.Projects), reverseSlugMap(manifest.Archives)
	pages := []string{rootIndex}
	current := prefix
	for part := range strings.SplitSeq(strings.TrimPrefix(dir, prefix+"/"), "/") {
		if dir == prefix || missingIndexSkipNames[strings.ToLower(part)] || strings.HasPrefix(part, ".") {
			break
		}
		current = path.Join(current, part)
		relative := path.Join(current, "index.md")
		_, _, err := files.read(relative)
		if os.IsNotExist(err) {
			meta, _, ok := missingIndexFrontmatter(vaultPath, *manifest, projects, archives, current)
			if !ok {
				break
			}
			raw, renderErr := renderDocument(meta, indexBlockStart+"\n"+indexBlockEnd)
			if renderErr != nil {
				return nil, renderErr
			}
			err = files.write(relative, []byte(raw), nil, 0o644, false)
		}
		if err != nil {
			return nil, err
		}
		pages = append(pages, relative)
	}
	var writeErr error
	maintainArchiveRootIndexWith(vaultPath, *manifest, func(_, relative, title string, links []string) []string {
		if writeErr == nil {
			writeErr = refreshArchiveContainer(files, relative, title, containerIndexBlock(links))
		}
		return nil
	})
	return pages, writeErr
}

// Older generated archive indexes could reserve the ID of a still-active
// project. Once the page is marked as a document archive, drop that exact
// binding and refresh its Skill catalog in the same filesystem transaction.
func removeLegacyArchiveBinding(files *documentChanges, vaultPath string, manifest *Manifest, projectID string) error {
	manifest.Archives = maps.Clone(manifest.Archives)
	manifest.ArchiveNames = maps.Clone(manifest.ArchiveNames)
	delete(manifest.Archives, projectID)
	delete(manifest.ArchiveNames, projectID)
	skills, _, err := deriveSkills(vaultPath, manifest.Projects, manifest.Archives)
	if err != nil {
		return err
	}
	manifest.Skills = skills
	manifest.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	next, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	raw, mode, err := files.read(manifestFileName)
	if err != nil {
		return err
	}
	return files.write(manifestFileName, append(next, '\n'), raw, mode, true)
}

func refreshArchiveContainer(files *documentChanges, relative, title, block string) error {
	raw, mode, err := files.read(relative)
	if os.IsNotExist(err) {
		content, err := renderDocument(Frontmatter{
			Title: title, Scope: "global", Type: TypeNavigation, Status: StatusVerified, IsIndex: boolPointer(true),
		}, block)
		if err != nil {
			return err
		}
		return files.write(relative, []byte(content), nil, 0o644, false)
	}
	if err != nil {
		return err
	}
	return files.write(relative, replaceGeneratedBlock(raw, block), raw, mode, true)
}

func replaceGeneratedBlock(raw []byte, block string) []byte {
	start := bytes.Index(raw, []byte(indexBlockStart))
	if start < 0 {
		return raw
	}
	end := bytes.Index(raw[start:], []byte(indexBlockEnd))
	if end < 0 {
		return raw
	}
	return bytes.Join([][]byte{raw[:start], []byte(block), raw[start+end+len(indexBlockEnd):]}, nil)
}

func refreshLocalNavigation(ctx context.Context, tx *sql.Tx, files *documentChanges, dir string) error {
	if dir == "." {
		return nil
	}
	relative := path.Join(dir, "index.md")
	var indexedHash sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT content_hash FROM entries WHERE path=?)`, relative).Scan(&indexedHash); err != nil {
		return err
	}
	indexed := indexedHash.Valid
	if !indexed && !rootLibraryNameAllowed(dir) {
		return nil // Inbox and other directories without their own index.
	}
	raw, mode, err := files.read(relative)
	if !indexed && os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if indexed && indexedHash.String != hashBytes(raw) {
		// Let auto-index rebuild the entire externally edited page, including
		// frontmatter, before treating it as a projected navigation change.
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT path,title,body FROM
		  (SELECT path,title,body,substr(path,length(?)+1) AS child FROM entries WHERE path>=? AND path<?)
		WHERE instr(child,'/')=0 OR
		  (substr(child,-9)='/index.md' AND instr(substr(child,1,length(child)-9),'/')=0)
		ORDER BY path`, dir+"/", dir+"/", dir+"0")
	if err != nil {
		return err
	}
	byPath := map[string]*scannedRecord{}
	var subdirectories, documents []string
	for rows.Next() {
		record := &scannedRecord{}
		entry := &record.entry
		if err := rows.Scan(&entry.Path, &entry.Title, &entry.Body); err != nil {
			rows.Close()
			return err
		}
		if entry.Path == relative || isReservedVaultPath(entry.Path) {
			continue
		}
		byPath[entry.Path] = record
		if path.Base(entry.Path) == "index.md" {
			subdirectories = append(subdirectories, path.Dir(entry.Path))
		} else {
			documents = append(documents, entry.Path)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	updated := replaceGeneratedBlock(raw, generatedIndexBlockForEntries(byPath, subdirectories, documents))
	if bytes.Equal(updated, raw) {
		return nil
	}
	if err := files.write(relative, updated, raw, mode, true); err != nil {
		return err
	}
	if indexed {
		body := strings.TrimRight(strings.ReplaceAll(ParseDocument(string(updated)).Body, "\r\n", "\n"), "\n \t")
		_, err = tx.ExecContext(ctx, `UPDATE entries SET body=?,content_hash=? WHERE path=?`, body, hashBytes(updated), relative)
	}
	return err
}
