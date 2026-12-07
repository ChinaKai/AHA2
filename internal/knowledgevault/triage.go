package knowledgevault

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type TriageAction string

const (
	TriageVerify  TriageAction = "verify"
	TriageArchive TriageAction = "archive"
)

// TriageDocument acts on a current owner-selected vault document. Check both
// identifiers so an old preview cannot act on a different file after a move
// or duplicate-ID reassignment. The Agent write gate does not govern owner
// actions.
func (m *Manager) TriageDocument(ctx context.Context, id, relative string, action TriageAction) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.enabled || m.reader == nil {
		return "", ErrDisabled
	}
	if !m.reader.IndexReady() || !VaultInitialized(m.config.VaultPath) {
		return "", writeError(WriteErrorUnavailable, "the knowledge vault index is not ready")
	}
	if action != TriageVerify && action != TriageArchive {
		return "", writeError(WriteErrorValidation, "invalid document action")
	}
	if err := ValidateRelativePath(relative); err != nil {
		return "", writeError(WriteErrorValidation, "invalid document path: %v", err)
	}
	if id == "" || IsGuideID(id) || isReservedVaultPath(relative) || isIndexDocumentPath(relative) ||
		strings.EqualFold(strings.SplitN(relative, "/", 2)[0], "archive") || !strings.EqualFold(path.Ext(relative), ".md") {
		return "", writeError(WriteErrorValidation, "the path must name an active knowledge document")
	}
	entry, err := m.reader.entryByPath(ctx, relative)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (entry.ID != id || entry.Path != relative)) {
		return "", writeError(WriteErrorNotFound, "the selected knowledge document could not be found")
	}
	if err != nil {
		return "", err
	}
	if entry.Archive || isSystemEntry(entry) || entry.Scope == "unknown" {
		return "", writeError(WriteErrorValidation, "the path must name a valid, active knowledge document")
	}

	root, err := os.OpenRoot(m.config.VaultPath)
	if err != nil {
		return "", err
	}
	defer root.Close()
	name := filepath.FromSlash(relative)
	if err := checkTriageDirectories(root, filepath.Dir(name), false); err != nil {
		return "", err
	}
	info, err := root.Lstat(name)
	if os.IsNotExist(err) {
		return "", writeError(WriteErrorNotFound, "the selected document file is missing")
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", writeError(WriteErrorValidation, "the selected document must be a regular file")
	}
	raw, err := root.ReadFile(name)
	if err != nil {
		return "", err
	}
	if entry.ContentHash != hashBytes(raw) {
		return "", writeError(WriteErrorRevisionConflict, "the document changed on disk; reload it before trying again")
	}

	if ParseDocument(string(raw)).Warning != "" {
		return "", writeError(WriteErrorValidation, "the document has invalid frontmatter")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	target := relative
	var restore func() error
	switch action {
	case TriageVerify:
		if entry.Status == StatusVerified {
			return relative, nil
		}
		updated, err := setVerifiedFrontmatter(raw, time.Now().UTC())
		if err != nil {
			return "", err
		}
		if err := writeTriageFile(root, name, updated, info.Mode().Perm()); err != nil {
			return "", err
		}
		restore = func() error { return writeTriageFile(root, name, raw, info.Mode().Perm()) }
	case TriageArchive:
		archived, err := archiveDocument(root, entry)
		if err != nil {
			return "", err
		}
		target = archived
		restore = func() error { return moveTriageFile(root, filepath.FromSlash(archived), name) }
	}

	if err := m.rebuildAfterTriageLocked(ctx); err != nil {
		if restoreErr := restore(); restoreErr != nil {
			return "", errors.Join(err, fmt.Errorf("restore knowledge document: %w", restoreErr))
		}
		// Repair the derived index even when the request has been cancelled.
		m.enabled = true
		_, restoreErr := m.rebuildLocked(context.Background())
		return "", errors.Join(err, restoreErr)
	}
	m.requestAutoCommit()
	return target, nil
}

func (m *Manager) rebuildAfterTriageLocked(ctx context.Context) error {
	if m.writeHook != nil {
		if err := m.writeHook(); err != nil {
			return fmt.Errorf("knowledge triage write hook: %w", err)
		}
	}
	_, err := m.rebuildLocked(ctx)
	return err
}

func setVerifiedFrontmatter(raw []byte, now time.Time) ([]byte, error) {
	return updateTriageFrontmatter(raw,
		triageField{"status", "!!str", StatusVerified},
		triageField{"updated", "!!str", now.Format(time.RFC3339)},
	)
}

type triageField struct {
	key, tag, value string
}

// Decode the YAML as nodes so custom fields and their types survive. Keep the
// Markdown body byte-for-byte, including the original line endings.
func updateTriageFrontmatter(raw []byte, updates ...triageField) ([]byte, error) {
	match := frontmatterPattern.FindSubmatchIndex(raw)
	if match == nil {
		return nil, writeError(WriteErrorValidation, "the document has no valid frontmatter")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw[match[2]:match[3]], &doc); err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, writeError(WriteErrorValidation, "the document has no valid frontmatter")
	}
	fields := doc.Content[0]
	for _, update := range updates {
		setTriageField(fields, update)
	}
	var header bytes.Buffer
	encoder := yaml.NewEncoder(&header)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	encoded := header.Bytes()
	eol := []byte("\n")
	if bytes.HasSuffix(raw[:match[2]], []byte("\r\n")) {
		eol = []byte("\r\n")
		encoded = bytes.ReplaceAll(encoded, []byte("\n"), eol)
	}
	return bytes.Join([][]byte{raw[:match[2]], encoded, []byte("---"), eol, raw[match[1]:]}, nil), nil
}

func setTriageField(fields *yaml.Node, update triageField) {
	value := &yaml.Node{Kind: yaml.ScalarNode, Tag: update.tag, Value: update.value}
	for i := 0; i < len(fields.Content); i += 2 {
		if fields.Content[i].Value != update.key {
			continue
		}
		field := fields.Content[i+1]
		if field.Anchor != "" {
			preserveTriageAnchor(fields, field)
		}
		value.HeadComment, value.LineComment, value.FootComment = field.HeadComment, field.LineComment, field.FootComment
		fields.Content[i+1] = value
		return
	}
	fields.Content = append(fields.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: update.key}, value)
}

// If another field refers to the old value, define its anchor at the first
// alias so the other fields still read the original value after verification.
func preserveTriageAnchor(node, old *yaml.Node) bool {
	for _, child := range node.Content {
		if child.Kind == yaml.AliasNode && child.Alias == old {
			*child = *old
			return true
		}
		if child != old && preserveTriageAnchor(child, old) {
			return true
		}
	}
	return false
}

func writeTriageFile(root *os.Root, name string, raw []byte, mode os.FileMode) error {
	dir := filepath.Dir(name)
	if err := checkTriageDirectories(root, dir, false); err != nil {
		return err
	}
	temp := filepath.Join(dir, ".triage-"+rand.Text()+".tmp")
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	if err := flushVaultTempFile(file, raw, mode); err != nil {
		return err
	}
	if err := root.Rename(temp, name); err != nil {
		return err
	}
	if directory, err := root.Open(dir); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}

// Lstat each component to reject symlinks even when they point inside the
// vault. os.Root also confines operations if a path is swapped concurrently.
func checkTriageDirectories(root *os.Root, dir string, create bool) error {
	if dir == "." {
		return nil
	}
	current := ""
	for _, part := range strings.Split(dir, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if os.IsNotExist(err) {
			if !create {
				return writeError(WriteErrorNotFound, "the selected document directory is missing")
			}
			if err := root.Mkdir(current, 0o755); err != nil && !os.IsExist(err) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return writeError(WriteErrorValidation, "document directories must not be symbolic links or regular files")
		}
	}
	return nil
}

func archiveDocument(root *os.Root, entry IndexEntry) (string, error) {
	target := path.Join("archive", entry.Path)
	if err := checkTriageDirectories(root, filepath.FromSlash(path.Dir(target)), true); err != nil {
		return "", err
	}
	archiveRoot := path.Join("archive", prefixFromPath(entry.Path))
	projectID := ""
	if strings.HasPrefix(entry.Path, "projects/") {
		projectID = entry.ProjectID
	}
	if err := ensureDocumentArchiveIndex(root, archiveRoot, projectID); err != nil {
		return "", err
	}
	ext := path.Ext(target)
	for attempt := 1; attempt <= 100; attempt++ {
		candidate := target
		if attempt > 1 {
			candidate = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(target, ext), attempt, ext)
		}
		err := moveTriageFile(root, filepath.FromSlash(entry.Path), filepath.FromSlash(candidate))
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		return candidate, nil
	}
	return "", writeError(WriteErrorRevisionConflict, "no unused archive filename is available")
}

// Bind the archive directory on disk so archived files keep their ownership
// even after the active project is deleted or changes its vault slug.
func ensureDocumentArchiveIndex(root *os.Root, archiveRoot, projectID string) error {
	name := filepath.FromSlash(path.Join(archiveRoot, "index.md"))
	info, err := root.Lstat(name)
	if os.IsNotExist(err) {
		content, err := renderDocument(Frontmatter{
			Title: humanizeSegment(path.Base(archiveRoot)), Scope: "archive", ProjectID: projectID,
			Type: TypeNavigation, Status: StatusVerified, IsIndex: boolPointer(true), DocArchive: true,
		}, indexBlockStart+"\n"+indexBlockEnd)
		if err != nil {
			return err
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		if err := flushVaultTempFile(file, []byte(content), 0o644); err != nil {
			return errors.Join(err, root.Remove(name))
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return writeError(WriteErrorValidation, "the archive index must be a regular file")
	}
	raw, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	doc := ParseDocument(string(raw))
	meta := doc.Frontmatter
	if doc.Warning != "" || (meta.ProjectID != "" && meta.ProjectID != projectID) ||
		(meta.DocArchive && meta.ProjectID != projectID) {
		return writeError(WriteErrorRevisionConflict, "the archive directory has a different or invalid binding")
	}
	if meta.DocArchive {
		return nil
	}
	// Reuse older generated document archive roots at the same location.
	// Whole-project archives keep the original project index when moved.
	if meta.Scope == "archive" && strings.Contains(doc.Body, indexBlockStart) && strings.Contains(doc.Body, indexBlockEnd) {
		updated, err := updateTriageFrontmatter(raw,
			triageField{"archive_documents", "!!bool", "true"},
			triageField{"project_id", "!!str", projectID},
		)
		if err != nil {
			return err
		}
		return writeTriageFile(root, name, updated, info.Mode().Perm())
	}
	if projectID != "" && meta.ProjectID == projectID {
		return nil
	}
	return writeError(WriteErrorRevisionConflict, "the archive directory has no matching binding")
}

// Link fails atomically if the destination exists. Remove the original only
// once the identical file is present at the archive path.
func moveTriageFile(root *os.Root, source, target string) error {
	if err := root.Link(source, target); err != nil {
		return err
	}
	if err := root.Remove(source); err != nil {
		return errors.Join(err, root.Remove(target))
	}
	return nil
}
