package knowledgevault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateTopicProjectsIndexAndMovesInboxDocument(t *testing.T) {
	manager, config, ctx := newWriteTestManager(t)
	const projectID = "project-new"
	project, err := manager.ProvisionProjectSpace(ctx, projectID, "New Project")
	if err != nil {
		t.Fatal(err)
	}
	prefix := "projects/" + project.Slug
	writeVaultTestFile(t, config.VaultPath, prefix+"/inbox/note.md", "---\nid: new-project-note\n---\n# Inbox note\n")
	writeVaultTestFile(t, config.VaultPath, prefix+"/Occupied", "keep")
	rebuildWithoutWarnings(t, manager, ctx)
	var rootID string
	if err := manager.WithReader(func(reader *Reader) error {
		root, err := reader.entryByPath(ctx, prefix+"/index.md")
		rootID = root.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for _, slug := range []string{"../escape", "inbox", "archive", "skills", "orphans", "index", ".git", "con", "topic.", "UPPER", " occupied"} {
		if _, err := manager.CreateTopic(ctx, projectID, "", slug, slug); errorCode(err) != WriteErrorValidation {
			t.Fatalf("slug %q error = %v", slug, err)
		}
	}
	if _, err := manager.CreateTopic(ctx, projectID, "", "occupied", "Occupied"); errorCode(err) != WriteErrorRevisionConflict {
		t.Fatalf("existing file error = %v", err)
	}
	if _, err := manager.CreateTopic(ctx, projectID, "new-project-note", "under-note", "Under note"); errorCode(err) != WriteErrorValidation {
		t.Fatalf("non-index parent error = %v", err)
	}

	injected := errors.New("injected index failure")
	manager.writeHook = func() error { return injected }
	if _, err := manager.CreateTopic(ctx, projectID, "", "systems", "Systems"); !errors.Is(err, injected) {
		t.Fatalf("failed create = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(config.VaultPath, prefix, "systems")); !os.IsNotExist(err) {
		t.Fatalf("failed create left a directory: %v", err)
	}
	manager.writeHook = nil
	topic, err := manager.CreateTopic(ctx, projectID, "", "systems", "Systems")
	if err != nil || topic.Path != prefix+"/systems/index.md" {
		t.Fatalf("create topic = %+v, %v", topic, err)
	}
	doc := ParseDocument(writeTestFile(t, config, topic.Path)).Frontmatter
	if doc.IsIndex == nil || !*doc.IsIndex || doc.Parent != rootID || doc.Type != "navigation" || doc.Status != StatusVerified {
		t.Fatalf("frontmatter = %+v", doc)
	}
	if entry := triageTestEntry(t, ctx, manager, topic.ID); !entry.IsIndex || entry.ParentID != rootID || entry.ProjectID != projectID {
		t.Fatalf("indexed topic = %+v", entry)
	}
	if _, err := manager.CreateTopic(ctx, projectID, "", "systems", "Duplicate"); errorCode(err) != WriteErrorRevisionConflict {
		t.Fatalf("duplicate create = %v", err)
	}
	target, err := manager.MoveDocument(ctx, "new-project-note", topic.ID, "", projectID)
	if err != nil || target != prefix+"/systems/note.md" {
		t.Fatalf("move = %q, %v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(config.VaultPath, prefix, "inbox", "note.md")); !os.IsNotExist(err) {
		t.Fatalf("source remained in inbox: %v", err)
	}
	if !strings.Contains(writeTestFile(t, config, prefix+"/index.md"), "[["+prefix+"/systems/index|Systems]]") ||
		!strings.Contains(writeTestFile(t, config, topic.Path), "[["+prefix+"/systems/note|Inbox note]]") {
		t.Fatal("generated indexes did not link the new topic and moved note")
	}
}
