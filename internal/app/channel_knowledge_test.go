package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	"github.com/ChinaKai/AHA2/internal/prompt"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	channelVaultProjectID   = "project_pet"
	channelLegacyProjectID  = "project_legacy"
	channelHostProjectID    = "project_channel_host"
	channelLibraryProjectID = "project_channel_library"
	channelSystemProjectID  = "project_channel_system"
)

type channelKnowledgeFixture struct {
	service       *Service
	database      *store.Store
	ctx           context.Context
	owner         domain.Owner
	instance      domain.ChannelInstance
	vaultProject  domain.Project
	legacyProject domain.Project
	hostProject   domain.Project
	model         domain.Model
}

func newChannelKnowledgeFixture(t *testing.T) *channelKnowledgeFixture {
	t.Helper()
	return newChannelKnowledgeFixtureWithPolicies(t, true)
}

// newChannelKnowledgeFixtureWithoutPolicies mirrors a channel instance created
// while the vault is the read source: no legacy host root and no channel
// policy. The read path must treat that as an explicit empty selection.
func newChannelKnowledgeFixtureWithoutPolicies(t *testing.T) *channelKnowledgeFixture {
	t.Helper()
	return newChannelKnowledgeFixtureWithPolicies(t, false)
}

func newChannelKnowledgeFixtureWithPolicies(t *testing.T, seedPolicies bool) *channelKnowledgeFixture {
	t.Helper()
	withUnsetEnv(t, knowledgeVaultReadProjectsEnv)
	ctx := context.Background()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(database, secretStore, &stubExecutor{})
	manager := buildVaultReadManager(t, true, vaultCanaryFiles())
	service.SetKnowledgeVault(manager, true)
	now := time.Now().UTC()

	owner := domain.Owner{ID: "owner-channel-vault", Username: "owner", PasswordHash: "hash", CreatedAt: now}
	if err := database.CreateOwner(ctx, owner); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "channel-plugin-vault", ProviderKey: "feishu", DisplayName: "Feishu",
		ManifestVersion: 1, PackageVersion: "1.0.0", ProtocolMin: 1, ProtocolMax: 1,
		ExecutablePath: "/bin/true", ExecutableSHA256: "digest", InstallState: "installed",
		Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	provider := domain.Provider{
		ID: "provider-channel-vault", Name: "Provider", BaseURL: "https://example.test/v1",
		AuthStyle: "bearer", CredentialRef: "provider/channel-vault/credential", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-channel-vault", Name: "Env", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-channel-vault", DisplayName: "Model", ProviderID: provider.ID,
		Source: domain.ModelSourceProvider, Backend: "codex", WireModel: "model", WireAPI: "chat",
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}

	vaultProject := domain.Project{ID: channelVaultProjectID, Name: "Pet", ProjectType: "folder", KnowledgePolicy: "enabled", KnowledgeState: domain.KnowledgeStateReady, CreatedAt: now, UpdatedAt: now}
	legacyProject := domain.Project{ID: channelLegacyProjectID, Name: "Legacy", ProjectType: "folder", KnowledgePolicy: "enabled", KnowledgeState: domain.KnowledgeStateReady, CreatedAt: now, UpdatedAt: now}
	libraryProject := domain.Project{ID: channelLibraryProjectID, Name: "Library", ProjectType: "knowledge", KnowledgePolicy: "enabled", KnowledgeState: domain.KnowledgeStateReady, CreatedAt: now, UpdatedAt: now}
	systemProject := domain.Project{ID: channelSystemProjectID, Name: "Pet System", ProjectType: "system", KnowledgePolicy: "none", KnowledgeState: domain.KnowledgeStateReady, CreatedAt: now, UpdatedAt: now}
	for _, project := range []domain.Project{vaultProject, legacyProject, libraryProject, systemProject} {
		if err := database.CreateProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []domain.Workspace{
		{ID: "workspace-channel-vault", ProjectID: vaultProject.ID, Name: "vault", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", AgentAPIMode: "auto", CreatedAt: now, UpdatedAt: now},
		{ID: "workspace-channel-legacy", ProjectID: legacyProject.ID, Name: "legacy", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", AgentAPIMode: "auto", CreatedAt: now, UpdatedAt: now},
	} {
		if err := database.CreateWorkspace(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	vaultRoot, err := database.EnsureKnowledgeRoot(ctx, "project", vaultProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	legacyRoot, err := database.EnsureKnowledgeRoot(ctx, "project", legacyProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	libraryRoot, err := database.EnsureKnowledgeRoot(ctx, "project", libraryProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	systemRoot, err := database.EnsureKnowledgeRoot(ctx, "project", systemProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	// These legacy rows must never be served for the vault-bound project, but
	// remain the source for the unbound project.
	for _, item := range []domain.KnowledgeEntry{
		{
			ID: "knowledge_pet_legacy_only", Scope: "project", ProjectID: vaultProject.ID, ParentID: vaultRoot.ID,
			Slug: "legacy-only", Type: "practice", Title: "Legacy only", Body: "must stay invisible",
			Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "knowledge_legacy_readable", Scope: "project", ProjectID: legacyProject.ID, ParentID: legacyRoot.ID,
			Slug: "legacy-readable", Type: "practice", Title: "Legacy readable", Body: "still legacy",
			Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "knowledge_library_note", Scope: "project", ProjectID: libraryProject.ID, ParentID: libraryRoot.ID,
			Slug: "library-note", Type: "practice", Title: "Library", Body: "dedicated library",
			Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "knowledge_system_note", Scope: "project", ProjectID: systemProject.ID, ParentID: systemRoot.ID,
			Slug: "system-note", Type: "practice", Title: "System", Body: "infrastructure",
			Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now,
		},
	} {
		if err := database.CreateKnowledge(ctx, item); err != nil {
			t.Fatal(err)
		}
	}

	hostProject := domain.Project{
		ID: channelHostProjectID, Name: "Channel", ProjectType: "channel",
		DefaultWorkspaceID: "workspace-channel-host", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}
	hostWorkspace := domain.Workspace{
		ID: "workspace-channel-host", ProjectID: hostProject.ID, Name: "host", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", AgentAPIMode: "auto", CreatedAt: now, UpdatedAt: now,
	}
	instance := domain.ChannelInstance{
		ID: "channel-instance-vault", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "device",
		Name: "feishu", Status: "ready", Revision: 1, HostProjectID: hostProject.ID,
		HostWorkspaceID: hostWorkspace.ID, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	}
	endpoints := []domain.ChannelEndpoint{
		{ID: "channel-endpoint-dm", InstanceID: instance.ID, Kind: domain.ChannelEndpointAssistantDM, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now},
		{ID: "channel-endpoint-group", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now},
	}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, endpoints); err != nil {
		t.Fatal(err)
	}
	if seedPolicies {
		hostRoot, err := database.EnsureKnowledgeRoot(ctx, "project", hostProject.ID)
		if err != nil {
			t.Fatal(err)
		}
		hostEntry := domain.KnowledgeEntry{
			ID: "knowledge_channel_host_note", Scope: "project", ProjectID: hostProject.ID, ParentID: hostRoot.ID,
			Slug: "host-note", Type: "practice", Title: "Host", Body: "channel infrastructure",
			Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		if err := database.CreateKnowledge(ctx, hostEntry); err != nil {
			t.Fatal(err)
		}
		if err := database.EnsureChannelKnowledgePolicies(ctx, instance.ID, hostRoot.ID, now); err != nil {
			t.Fatal(err)
		}
	}
	return &channelKnowledgeFixture{
		service: service, database: database, ctx: ctx, owner: owner, instance: instance,
		vaultProject: vaultProject, legacyProject: legacyProject, hostProject: hostProject, model: model,
	}
}

func (f *channelKnowledgeFixture) runningTurn(t *testing.T, project domain.Project, workspaceID string) (domain.Task, domain.Turn) {
	t.Helper()
	task, err := f.service.CreateTask(f.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspaceID, Title: "knowledge", Request: "knowledge",
		ModelID: f.model.ID, StartMode: "manual", Isolation: "inplace", Filesystem: "workspace-write", Approval: "never",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	message := domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "knowledge", CreatedAt: now}
	round := domain.TaskRound{ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: now, StartedAt: now}
	turn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main",
		InputMessageID: message.ID, Status: domain.TurnRunning, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		Attempt: 1, Required: true, QueuedAt: now, PreparedAt: now,
	}
	if _, _, err := f.database.CreateMessageRoundAndTurn(f.ctx, message, round, turn); err != nil {
		t.Fatal(err)
	}
	stored, err := f.database.Turn(f.ctx, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task, stored
}

func knowledgeEntryIDs(items []domain.KnowledgeEntry) map[string]bool {
	result := map[string]bool{}
	for _, item := range items {
		result[item.ID] = true
	}
	return result
}

func channelEntries(t *testing.T, fixture *channelKnowledgeFixture, endpoint string) []domain.KnowledgeEntry {
	t.Helper()
	entries, err := fixture.service.channelAllowedKnowledge(fixture.ctx, fixture.instance.ID, endpoint, "")
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// groupConversation opens an active group conversation for chatID on the
// fixture's group endpoint and returns its ID.
func groupConversation(t *testing.T, fixture *channelKnowledgeFixture, chatID string) string {
	t.Helper()
	now := time.Now().UTC()
	conversation := domain.ChannelConversation{
		ID: domain.NewID("channel_conversation"), InstanceID: fixture.instance.ID, EndpointID: "channel-endpoint-group",
		ScopeKeyVersion: 2, ScopeKey: "group:" + chatID, ExternalChatID: chatID, Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	session := domain.ChannelSession{ID: domain.NewID("channel_session"), Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}
	if err := fixture.database.CreateChannelConversation(fixture.ctx, conversation, session); err != nil {
		t.Fatal(err)
	}
	return conversation.ID
}

func setGroupAccess(t *testing.T, fixture *channelKnowledgeFixture, chatID, workspaceID string, knowledge bool) {
	t.Helper()
	if _, err := fixture.database.SetChannelGroupAccess(fixture.ctx, fixture.instance.ID, fixture.owner.ID, chatID, workspaceID, knowledge, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func groupEntries(t *testing.T, fixture *channelKnowledgeFixture, conversationID string) []domain.KnowledgeEntry {
	t.Helper()
	entries, err := fixture.service.channelAllowedKnowledge(fixture.ctx, fixture.instance.ID, domain.ChannelEndpointGroupDigitalHuman, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// A group reads nothing until it picks a Workspace and switches knowledge on:
// no row, a Workspace with knowledge off, and an unknown conversation all read
// empty even though every source holds entries.
func TestChannelGroupKnowledgeDefaultsToNothing(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	conversationID := groupConversation(t, fixture, "oc_default")
	if entries := groupEntries(t, fixture, conversationID); len(entries) != 0 {
		t.Fatalf("unconfigured group read %d entries: %#v", len(entries), entries)
	}
	setGroupAccess(t, fixture, "oc_default", "workspace-channel-vault", false)
	if entries := groupEntries(t, fixture, conversationID); len(entries) != 0 {
		t.Fatalf("group with knowledge off read %d entries: %#v", len(entries), entries)
	}
	if entries := groupEntries(t, fixture, ""); len(entries) != 0 {
		t.Fatalf("group without a conversation read %d entries: %#v", len(entries), entries)
	}
}

// With knowledge on, a group reads only the Project that owns its Workspace,
// from that Project's current read source. Global knowledge, the channel host,
// dedicated libraries, other Projects and the vault Project's legacy rows stay
// out. Another group of the same instance is unaffected.
func TestChannelGroupKnowledgeReadsOnlyTheSelectedWorkspaceProject(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	vaultGroup := groupConversation(t, fixture, "oc_vault")
	legacyGroup := groupConversation(t, fixture, "oc_legacy")
	otherGroup := groupConversation(t, fixture, "oc_other")
	setGroupAccess(t, fixture, "oc_vault", "workspace-channel-vault", true)
	setGroupAccess(t, fixture, "oc_legacy", "workspace-channel-legacy", true)

	entries := groupEntries(t, fixture, vaultGroup)
	ids := knowledgeEntryIDs(entries)
	if !ids["knowledge_pet_note"] {
		t.Fatalf("vault group missing its project knowledge: %#v", entries)
	}
	for _, entry := range entries {
		if entry.Scope != "project" || entry.ProjectID != channelVaultProjectID {
			t.Fatalf("vault group leaked another space: %#v", entry)
		}
	}
	for _, unwanted := range []string{"knowledge_shared", "knowledge_legacy_readable", "knowledge_library_note", "knowledge_channel_host_note", "knowledge_system_note", "knowledge_pet_legacy_only"} {
		if ids[unwanted] {
			t.Fatalf("vault group leaked %s: %#v", unwanted, entries)
		}
	}

	entries = groupEntries(t, fixture, legacyGroup)
	ids = knowledgeEntryIDs(entries)
	if !ids["knowledge_legacy_readable"] {
		t.Fatalf("legacy group missing its project knowledge: %#v", entries)
	}
	for _, entry := range entries {
		if entry.ProjectID != channelLegacyProjectID {
			t.Fatalf("legacy group leaked another space: %#v", entry)
		}
	}
	if ids["knowledge_shared"] || ids["knowledge_pet_note"] {
		t.Fatalf("legacy group leaked other knowledge: %#v", entries)
	}
	if entries := groupEntries(t, fixture, otherGroup); len(entries) != 0 {
		t.Fatalf("another group's access leaked into an unconfigured group: %#v", entries)
	}
}

func TestSharedSnapshotAfterGroupKnowledgeRevocation(t *testing.T) {
	f := newChannelKnowledgeFixture(t)
	const chat = "oc_snapshot"
	conversation := groupConversation(t, f, chat)
	setGroupAccess(t, f, chat, "workspace-channel-legacy", true)
	ws := domain.Workspace{Transport: "native", RootPath: t.TempDir()}
	build := func(task, turn, address string) prompt.BuildResult {
		t.Helper()
		result, err := f.service.prompts.Build(f.ctx, prompt.BuildInput{
			Workspace: ws, Task: domain.Task{ID: task}, CurrentTurnID: turn,
			Agent: domain.TaskAgent{AgentID: "main", Role: "main"}, AgentAPIURL: address,
			KnowledgeEnabled: true, ProjectKnowledge: groupEntries(t, f, conversation),
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	acquire := func(result prompt.BuildResult) func() {
		t.Helper()
		files := make(map[string]string, len(result.SharedManifest))
		for _, item := range result.SharedManifest {
			files[item.Path] = item.Content
		}
		release, err := f.service.materializeSharedContext(f.ctx, ws, ws.RootPath, result.SharedRoot, files)
		if err != nil {
			t.Errorf("acquiring shared snapshot: %v", err)
			return func() {}
		}
		return release
	}

	// Two overlapping Turns can share one directory, but another Task with
	// identical content must retain an independent copy.
	first := build("task-a", "one", "http://127.0.0.1:41001")
	second := build("task-a", "two", "http://127.0.0.1:41002")
	other := build("task-b", "three", "http://127.0.0.1:41003")
	if first.SharedRoot != second.SharedRoot || first.SharedRoot == other.SharedRoot {
		t.Fatal("snapshot sharing did not follow Task boundaries")
	}
	var wg sync.WaitGroup
	var releaseFirst, releaseSecond, releaseOther func()
	wg.Go(func() { releaseFirst = acquire(first) })
	wg.Go(func() { releaseSecond = acquire(second) })
	wg.Go(func() { releaseOther = acquire(other) })
	wg.Wait()
	defer releaseOther()

	setGroupAccess(t, f, chat, "workspace-channel-legacy", false)
	revoked := build("task-a", "four", "http://127.0.0.1:41002")
	if revoked.SharedRoot == first.SharedRoot || strings.Contains(revoked.EffectivePrompt, first.SharedRoot) {
		t.Fatal("new Turn still points to the previously authorized snapshot")
	}
	for _, item := range revoked.SharedManifest {
		if strings.Contains(item.Content, "legacy-readable") || strings.Contains(item.Content, "still legacy") {
			t.Fatalf("revoked knowledge survived in %s", item.ID)
		}
	}
	releaseRevoked := acquire(revoked)
	defer releaseRevoked()
	note := func(root string) string { return filepath.Join(root, "knowledge", "project", "legacy-readable.md") }
	if _, err := os.Stat(note(revoked.SharedRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("revoked note in new snapshot: %v", err)
	}
	releaseFirst()
	for _, root := range []string{first.SharedRoot, other.SharedRoot} {
		if _, err := os.Stat(note(root)); err != nil {
			t.Fatalf("active snapshot lost its note: %v", err)
		}
	}
	releaseSecond()
	if _, err := os.Stat(first.SharedRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old snapshot survived its last reference: %v", err)
	}
	if _, err := os.Stat(note(other.SharedRoot)); err != nil {
		t.Fatalf("cleanup removed the other Task's note: %v", err)
	}
}

// A saved Workspace that is gone or no longer selectable (here the channel's
// own host Workspace) reads as empty instead of widening the scope.
func TestChannelGroupKnowledgeFailsClosedOnInvalidWorkspace(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	for _, workspaceID := range []string{"workspace-does-not-exist", "workspace-channel-host"} {
		chatID := "oc_" + workspaceID
		conversationID := groupConversation(t, fixture, chatID)
		setGroupAccess(t, fixture, chatID, workspaceID, true)
		if entries := groupEntries(t, fixture, conversationID); len(entries) != 0 {
			t.Fatalf("invalid workspace %s granted %d entries: %#v", workspaceID, len(entries), entries)
		}
	}
}

// Deleting the selected Workspace resets the group's access row, so the group
// is back at zero access.
func TestDeletingGroupWorkspaceResetsAccess(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	conversationID := groupConversation(t, fixture, "oc_deleted")
	setGroupAccess(t, fixture, "oc_deleted", "workspace-channel-legacy", true)
	if !knowledgeEntryIDs(groupEntries(t, fixture, conversationID))["knowledge_legacy_readable"] {
		t.Fatal("group did not read its workspace project before deletion")
	}
	if err := fixture.database.DeleteWorkspaceWithSyncTombstone(fixture.ctx, "workspace-channel-legacy"); err != nil {
		t.Fatal(err)
	}
	access, err := fixture.database.ChannelGroupAccess(fixture.ctx, fixture.instance.ID, "oc_deleted")
	if err != nil {
		t.Fatal(err)
	}
	if access.WorkspaceID != "" || access.KnowledgeEnabled {
		t.Fatalf("deleted workspace left group access %#v", access)
	}
	if entries := groupEntries(t, fixture, conversationID); len(entries) != 0 {
		t.Fatalf("group still reads after its workspace was deleted: %#v", entries)
	}
}

// A broken authoritative vault fails the group read instead of serving the
// legacy rows or anything wider.
func TestChannelGroupKnowledgeFailsClosedOnReadError(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	conversationID := groupConversation(t, fixture, "oc_broken")
	setGroupAccess(t, fixture, "oc_broken", "workspace-channel-vault", true)
	fixture.service.SetKnowledgeVault(failingKnowledgeVault{err: errors.New("index connection lost")}, true)
	entries, err := fixture.service.channelAllowedKnowledge(fixture.ctx, fixture.instance.ID, domain.ChannelEndpointGroupDigitalHuman, conversationID)
	if err == nil {
		t.Fatalf("broken vault read succeeded with %#v", entries)
	}
}

// A private chat is the bound Owner and reads everything whatever the groups
// selected. Channel and system hosts stay out; a ready dedicated library is
// included.
func TestChannelDmKnowledgeReadsAllSpacesRegardlessOfGroupAccess(t *testing.T) {
	for _, configured := range []bool{false, true} {
		fixture := newChannelKnowledgeFixture(t)
		if configured {
			groupConversation(t, fixture, "oc_dm_case")
			setGroupAccess(t, fixture, "oc_dm_case", "workspace-channel-legacy", true)
		}
		entries := channelEntries(t, fixture, domain.ChannelEndpointAssistantDM)
		ids := knowledgeEntryIDs(entries)
		if len(ids) != len(entries) {
			t.Fatalf("private chat returned duplicate entries: %#v", entries)
		}
		for _, want := range []string{"knowledge_shared", "knowledge_pet_note", "knowledge_legacy_readable", "knowledge_library_note"} {
			if !ids[want] {
				t.Fatalf("private chat (group configured=%v) missing %s: %#v", configured, want, entries)
			}
		}
		for _, unwanted := range []string{"knowledge_pet_legacy_only", "knowledge_pet_stale", "knowledge_channel_host_note", "knowledge_system_note"} {
			if ids[unwanted] {
				t.Fatalf("private chat leaked %s: %#v", unwanted, entries)
			}
		}
	}
}

// A v142-era legacy project can still be uninitialized while the vault is off.
// The private chat must keep serving its legacy knowledge instead of dropping
// every upgraded project until reconciliation runs.
func TestChannelDmKnowledgeIncludesLegacyProjectsWithoutReadyState(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	fixture.service.SetKnowledgeVault(nil, false)
	for _, projectID := range []string{channelVaultProjectID, channelLegacyProjectID, channelLibraryProjectID} {
		if err := fixture.database.SetProjectKnowledgeState(fixture.ctx, projectID, domain.KnowledgeStateUninitialized); err != nil {
			t.Fatal(err)
		}
	}
	dmIDs := knowledgeEntryIDs(channelEntries(t, fixture, domain.ChannelEndpointAssistantDM))
	for _, want := range []string{"knowledge_pet_legacy_only", "knowledge_legacy_readable", "knowledge_library_note"} {
		if !dmIDs[want] {
			t.Fatalf("private chat dropped uninitialized legacy project knowledge %s: %#v", want, dmIDs)
		}
	}
	if dmIDs["knowledge_channel_host_note"] || dmIDs["knowledge_system_note"] {
		t.Fatalf("private chat leaked infrastructure: %#v", dmIDs)
	}
}

func TestAppendUniqueKnowledgeEntriesDropsOverlap(t *testing.T) {
	result := []domain.KnowledgeEntry{}
	seen := map[string]bool{}
	appendUniqueKnowledgeEntries(&result, seen, []domain.KnowledgeEntry{{ID: "a"}, {ID: "b"}})
	appendUniqueKnowledgeEntries(&result, seen, []domain.KnowledgeEntry{{ID: "b"}, {ID: "c"}, {ID: ""}})
	if len(result) != 3 || result[0].ID != "a" || result[1].ID != "b" || result[2].ID != "c" {
		t.Fatalf("dedupe result = %#v", result)
	}
}

func TestGlobalKnowledgeGateIsIndependentOfProjectBinding(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	global, globalStale, source, err := fixture.service.globalKnowledgeForTask(fixture.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if source != "vault" {
		t.Fatalf("global source=%s, want vault", source)
	}
	if !knowledgeEntryIDs(global)["knowledge_shared"] || len(globalStale) != 0 {
		t.Fatalf("global entries=%#v stale=%#v", global, globalStale)
	}
	// The unbound project still reads legacy, while global comes from the vault.
	project, _, projectSource, err := fixture.service.projectKnowledgeForTask(fixture.ctx, fixture.legacyProject.ID, domain.ProductLine{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if projectSource != "legacy" || !knowledgeEntryIDs(project)["knowledge_legacy_readable"] {
		t.Fatalf("legacy project source=%s entries=%#v", projectSource, project)
	}
	if knowledgeEntryIDs(project)["knowledge_shared"] {
		t.Fatal("legacy project read leaked a vault global entry")
	}
}

type failingKnowledgeVault struct {
	err error
}

func (f failingKnowledgeVault) Config() knowledgevault.Config                       { return knowledgevault.Config{} }
func (f failingKnowledgeVault) Enabled() bool                                       { return true }
func (f failingKnowledgeVault) WithReader(func(*knowledgevault.Reader) error) error { return f.err }
func (f failingKnowledgeVault) SetRuntimeWrite(bool)                                {}
func (f failingKnowledgeVault) RuntimeWriteEnabled() bool                           { return true }
func (f failingKnowledgeVault) WriteKnowledge(context.Context, knowledgevault.WriteRequest) (knowledgevault.WriteResult, error) {
	return knowledgevault.WriteResult{}, f.err
}
func (f failingKnowledgeVault) CreateTopic(context.Context, string, string, string, string) (knowledgevault.WriteResult, error) {
	return knowledgevault.WriteResult{}, f.err
}

func (f failingKnowledgeVault) MoveDocument(context.Context, string, string, string, string) (string, error) {
	return "", f.err
}
func (f failingKnowledgeVault) ArchiveDocument(context.Context, string, string) (string, error) {
	return "", f.err
}
func (f failingKnowledgeVault) KnowledgeFeedback(context.Context, knowledgevault.FeedbackRequest) (knowledgevault.FeedbackResult, error) {
	return knowledgevault.FeedbackResult{}, f.err
}
func (f failingKnowledgeVault) CreateSkillPackage(context.Context, knowledgevault.SkillWriteRequest) (knowledgevault.SkillWriteResult, error) {
	return knowledgevault.SkillWriteResult{}, f.err
}
func (f failingKnowledgeVault) UpdateSkillPackage(context.Context, knowledgevault.SkillWriteRequest) (knowledgevault.SkillWriteResult, error) {
	return knowledgevault.SkillWriteResult{}, f.err
}
func (f failingKnowledgeVault) DeleteSkillPackage(context.Context, string) (knowledgevault.SkillWriteResult, error) {
	return knowledgevault.SkillWriteResult{}, f.err
}
func (f failingKnowledgeVault) CheckProjectSpacePrerequisites() error { return f.err }
func (f failingKnowledgeVault) ProvisionProjectSpace(context.Context, string, string) (knowledgevault.ProjectSpaceResult, error) {
	return knowledgevault.ProjectSpaceResult{}, f.err
}
func (f failingKnowledgeVault) Rebuild(context.Context) (knowledgevault.RebuildReport, error) {
	return knowledgevault.RebuildReport{}, f.err
}
func (f failingKnowledgeVault) RenameProjectSpace(string, string) error { return f.err }
func (f failingKnowledgeVault) ArchiveProjectSpace(context.Context, string) (string, error) {
	return "", f.err
}
func (f failingKnowledgeVault) RemoveEmptyProjectSpace(context.Context, string) (knowledgevault.ProjectSpaceCleanupResult, error) {
	return knowledgevault.ProjectSpaceCleanupResult{}, f.err
}
func (f failingKnowledgeVault) SweepProjectSpaceTrash() (knowledgevault.ProjectSpaceTrashSweepResult, error) {
	return knowledgevault.ProjectSpaceTrashSweepResult{}, nil
}

func TestKnowledgeReadFailsClosedWhenTheVaultIsUnreadable(t *testing.T) {
	withUnsetEnv(t, knowledgeVaultReadProjectsEnv)
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	project := domain.Project{ID: "project-fail-closed", Name: "Fail", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	root, err := database.EnsureKnowledgeRoot(ctx, "project", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	legacy := domain.KnowledgeEntry{
		ID: "knowledge-fail-closed-legacy", Scope: "project", ProjectID: project.ID, ParentID: root.ID,
		Slug: "legacy", Type: "practice", Title: "Legacy", Body: "must not be used",
		Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateKnowledge(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	service := NewService(database, nil, &stubExecutor{})
	readerErr := errors.New("index connection lost")
	service.SetKnowledgeVault(failingKnowledgeVault{err: readerErr}, true)
	if !service.vaultReadEnabled(project.ID) {
		t.Fatal("unreadable vault was not treated as the authoritative source")
	}
	if _, vault, err := service.readVaultProjectKnowledge(ctx, project.ID); err == nil || !vault {
		t.Fatalf("project read did not fail closed: vault=%v err=%v", vault, err)
	}
	if _, _, vault, err := service.readVaultGlobalKnowledge(ctx); err == nil || !vault {
		t.Fatalf("global read did not fail closed: vault=%v err=%v", vault, err)
	}
	if _, _, _, err := service.projectKnowledgeForTask(ctx, project.ID, domain.ProductLine{}, false); err == nil {
		t.Fatal("task project knowledge silently fell back to legacy")
	}
	if _, _, _, err := service.globalKnowledgeForTask(ctx, false); err == nil {
		t.Fatal("task global knowledge silently fell back to legacy")
	}
	if snapshot, ok := service.vaultKnowledgeForProject(ctx, project.ID); ok ||
		len(snapshot.Project)+len(snapshot.Global)+len(snapshot.Stale) != 0 {
		t.Fatalf("vaultKnowledgeForProject fell back to legacy: ok=%v snapshot=%#v", ok, snapshot)
	}
}

func TestApplicableAgentKnowledgeRoutesVaultAndLegacyProjects(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	vaultTask, vaultTurn := fixture.runningTurn(t, fixture.vaultProject, "workspace-channel-vault")
	items, err := fixture.service.ApplicableAgentKnowledge(fixture.ctx, agentapi.Claims{
		TaskID: vaultTask.ID, AgentID: vaultTurn.AgentID, TurnID: vaultTurn.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := knowledgeEntryIDs(items)
	if !ids["knowledge_pet_note"] || !ids["knowledge_shared"] {
		t.Fatalf("vault-bound agent knowledge missing vault entries: %#v", items)
	}
	if ids["knowledge_pet_legacy_only"] {
		t.Fatalf("agent API served a legacy row for a vault-bound project: %#v", items)
	}

	legacyTask, legacyTurn := fixture.runningTurn(t, fixture.legacyProject, "workspace-channel-legacy")
	items, err = fixture.service.ApplicableAgentKnowledge(fixture.ctx, agentapi.Claims{
		TaskID: legacyTask.ID, AgentID: legacyTurn.AgentID, TurnID: legacyTurn.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	ids = knowledgeEntryIDs(items)
	if !ids["knowledge_legacy_readable"] {
		t.Fatalf("unbound project did not read legacy knowledge: %#v", items)
	}
	// Global is gated independently, so the unbound project still gets the
	// vault global library instead of the legacy one.
	if !ids["knowledge_shared"] {
		t.Fatalf("unbound project did not use the vault global source: %#v", items)
	}
}

func TestChannelKnowledgeWithoutReadyIndexKeepsLegacyAndDoesNotPanic(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	// An enabled manager whose index has not been built yet has a nil index.
	// Channel knowledge must treat every ID as not-found in the vault and stay
	// on the legacy path instead of panicking.
	fixture.service.SetKnowledgeVault(buildVaultSkillManagerWithoutIndex(t), true)
	if _, found, err := fixture.service.vaultEntryByID(fixture.ctx, "knowledge_pet_legacy_only"); err != nil || found {
		t.Fatalf("unready vault lookup found=%v err=%v", found, err)
	}
	entries, err := fixture.service.channelAllowedKnowledge(fixture.ctx, fixture.instance.ID, domain.ChannelEndpointAssistantDM, "")
	if err != nil {
		t.Fatal(err)
	}
	ids := knowledgeEntryIDs(entries)
	for _, want := range []string{"knowledge_pet_legacy_only", "knowledge_legacy_readable"} {
		if !ids[want] {
			t.Fatalf("unready index did not keep the legacy path for %s: %#v", want, entries)
		}
	}
}

func TestChannelKnowledgeRuntimeReadOffBypassesBrokenVaultProbe(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	readerErr := errors.New("index connection lost")
	// runtimeRead=off forces the legacy source. The resolver must not touch a
	// broken vault reader, otherwise a forced legacy read becomes an error.
	fixture.service.SetKnowledgeVault(failingKnowledgeVault{err: readerErr}, false)
	entries, err := fixture.service.channelAllowedKnowledge(fixture.ctx, fixture.instance.ID, domain.ChannelEndpointAssistantDM, "")
	if err != nil {
		t.Fatalf("runtimeRead=off channel read failed: %v", err)
	}
	if !knowledgeEntryIDs(entries)["knowledge_pet_legacy_only"] {
		t.Fatalf("runtimeRead=off did not use the legacy source: %#v", entries)
	}
	// With runtimeRead on the same broken reader is authoritative, so the
	// channel read must fail closed rather than serving the legacy rows.
	fixture.service.SetKnowledgeVault(failingKnowledgeVault{err: readerErr}, true)
	if _, err := fixture.service.channelAllowedKnowledge(fixture.ctx, fixture.instance.ID, domain.ChannelEndpointAssistantDM, ""); err == nil {
		t.Fatal("runtimeRead=on channel read silently fell back to legacy")
	}
}

func TestPetKnowledgeProposalsFollowTheReadSource(t *testing.T) {
	service, database, _, project := knowledgeRouteFixture(t, "project_other")
	ctx := context.Background()
	setKnowledgeAutoApprove(t, database, false)
	now := time.Now().UTC()
	root, err := database.EnsureKnowledgeRoot(ctx, "project", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	legacyEntry := domain.KnowledgeEntry{
		ID: "knowledge_pet_legacy_proposal_target", Scope: "project", ProjectID: project.ID, ParentID: root.ID,
		Slug: "legacy-proposal", Type: "practice", Title: "Legacy proposal", Body: "old proposal target",
		Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateKnowledge(ctx, legacyEntry); err != nil {
		t.Fatal(err)
	}
	legacyProposal, err := database.CreateKnowledgeProposal(ctx, domain.KnowledgeProposal{
		ID: "proposal-legacy-visible", EntryID: legacyEntry.ID, BaseRevision: legacyEntry.Revision, Proposed: legacyEntry,
		Status: domain.KnowledgeProposalPending, ReviewMode: "manual", TargetSource: domain.KnowledgeProposalTargetLegacy,
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := service.PetSubmitKnowledge(ctx, "project", project.ID, []KnowledgeCandidate{{
		Type: "practice", Title: "Vault proposal", Body: vaultRouteBody(), Confidence: 0.9,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(submitted.Proposals) != 1 {
		t.Fatalf("vault proposals=%#v", submitted.Proposals)
	}
	view, err := service.PetListKnowledge(ctx, "project", project.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Proposals) != 1 || view.Proposals[0].ID != submitted.Proposals[0].ID {
		t.Fatalf("vault-routed project listed mixed proposals: %#v", view.Proposals)
	}
	if service.KnowledgeProposalVisible(legacyProposal) {
		t.Fatal("legacy proposal was visible for a vault-routed project")
	}

	// The reverse direction: an unbound project keeps the legacy proposal and
	// must not show a vault proposal it cannot publish.
	legacyService, legacyDatabase, _, legacyProject := knowledgeRouteFixture(t, "project_unbound_proposals")
	setKnowledgeAutoApprove(t, legacyDatabase, false)
	legacySubmitted, err := legacyService.PetSubmitKnowledge(ctx, "project", legacyProject.ID, []KnowledgeCandidate{{
		Type: "practice", Title: "Legacy proposal", Body: "unbound project keeps legacy proposals", Confidence: 0.9,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(legacySubmitted.Proposals) != 1 {
		t.Fatalf("legacy proposals=%#v", legacySubmitted.Proposals)
	}
	legacyView, err := legacyService.PetListKnowledge(ctx, "project", legacyProject.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyView.Proposals) != 1 || legacyView.Proposals[0].ID != legacySubmitted.Proposals[0].ID {
		t.Fatalf("unbound project did not list its legacy proposal: %#v", legacyView.Proposals)
	}
}

// A channel created while the vault is the read source has no legacy policy
// rows. Its groups still read nothing until configured, and a configured group
// reads only its Workspace's Project; the private chat reads everything.
func TestChannelKnowledgeUnconfiguredVaultInstanceKeepsGroupEmptyAndDmAll(t *testing.T) {
	fixture := newChannelKnowledgeFixtureWithoutPolicies(t)
	conversationID := groupConversation(t, fixture, "oc_unconfigured")
	if entries := groupEntries(t, fixture, conversationID); len(entries) != 0 {
		t.Fatalf("unconfigured group read granted %d entries: %#v", len(entries), entries)
	}
	dmIDs := knowledgeEntryIDs(channelEntries(t, fixture, domain.ChannelEndpointAssistantDM))
	for _, want := range []string{"knowledge_shared", "knowledge_pet_note", "knowledge_legacy_readable", "knowledge_library_note"} {
		if !dmIDs[want] {
			t.Fatalf("unconfigured private chat missing %s: %#v", want, dmIDs)
		}
	}
	setGroupAccess(t, fixture, "oc_unconfigured", "workspace-channel-vault", true)
	ids := knowledgeEntryIDs(groupEntries(t, fixture, conversationID))
	if !ids["knowledge_root_project_pet"] || !ids["knowledge_pet_note"] {
		t.Fatalf("configured group did not read its project: %#v", ids)
	}
	if ids["knowledge_legacy_readable"] || ids["knowledge_pet_legacy_only"] || ids["knowledge_shared"] {
		t.Fatalf("configured group leaked unselected knowledge: %#v", ids)
	}
}
