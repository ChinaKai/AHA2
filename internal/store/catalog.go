package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) CreateProject(ctx context.Context, project domain.Project) error {
	project.UpdatedAt = s.sharedTimeVersion(ctx, "project", project.ID, project.UpdatedAt)
	if _, ok := onboardingClaim(ctx, "project"); ok {
		if err := s.inClaimTx(ctx, "project", project.ID, func(tx *sql.Tx) error { return insertProject(ctx, tx, project) }); err != nil {
			return err
		}
	} else if err := insertProject(ctx, s.db, project); err != nil {
		return err
	}
	return s.createProjectKnowledgeRoots(withoutOnboardingClaim(ctx), project)
}

// CreateProjectWithWorkspace commits the first workspace and its project
// together so a retry cannot leave a second, empty project behind.
func (s *Store) CreateProjectWithWorkspace(ctx context.Context, project domain.Project, workspace domain.Workspace) error {
	project.UpdatedAt = s.sharedTimeVersion(ctx, "project", project.ID, project.UpdatedAt)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertProject(ctx, tx, project); err != nil {
		return err
	}
	if err := insertWorkspace(ctx, tx, workspace); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := s.createProjectKnowledgeRoots(ctx, project); err != nil {
		log.Printf("initialize legacy knowledge for project %s: %v", project.ID, err)
	}
	return nil
}

func insertProject(ctx context.Context, exec snapshotExecer, project domain.Project) error {
	_, err := exec.ExecContext(
		ctx,
		`INSERT INTO projects(id,name,description,project_type,repository_identity,default_workspace_id,default_branch,knowledge_policy,knowledge_revision,knowledge_state,created_at,updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		project.ID, project.Name, project.Description, project.ProjectType, project.RepositoryIdentity, project.DefaultWorkspaceID,
		project.DefaultBranch, project.KnowledgePolicy, project.KnowledgeRevision, knowledgeStateOrDefault(project.KnowledgeState), timeString(project.CreatedAt), timeString(project.UpdatedAt),
	)
	return err
}

func (s *Store) createProjectKnowledgeRoots(ctx context.Context, project domain.Project) error {
	if s.legacyKnowledgeRootsEnabled(project.ID) {
		_, err := s.EnsureKnowledgeRoot(ctx, "project", project.ID)
		if err != nil {
			return err
		}
	}
	if project.ProjectType == "knowledge" {
		_, err := s.EnsureKnowledgeLibraryForProject(ctx, project)
		return err
	}
	return nil
}

func (s *Store) ListProjects(ctx context.Context) ([]domain.Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,description,project_type,repository_identity,default_workspace_id,default_branch,knowledge_policy,knowledge_revision,knowledge_state,created_at,updated_at FROM projects ORDER BY created_at DESC,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Project{}
	for rows.Next() {
		var item domain.Project
		var createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &item.ProjectType, &item.RepositoryIdentity, &item.DefaultWorkspaceID, &item.DefaultBranch, &item.KnowledgePolicy, &item.KnowledgeRevision, &item.KnowledgeState, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) ListProjectsPage(ctx context.Context, cursorAt time.Time, cursorID string, limit int) ([]domain.Project, bool, error) {
	query := `SELECT id,name,description,project_type,repository_identity,default_workspace_id,default_branch,knowledge_policy,knowledge_revision,knowledge_state,created_at,updated_at FROM projects
		WHERE project_type<>'knowledge'`
	args := []any{}
	if !cursorAt.IsZero() && cursorID != "" {
		// The cursor tracks the ORDER BY column. Comparing it against a different
		// column silently skips or repeats rows at page boundaries.
		query += ` AND (created_at<? OR (created_at=? AND id<?))`
		cursor := timeString(cursorAt)
		args = append(args, cursor, cursor, cursorID)
	}
	query += ` ORDER BY created_at DESC,id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]domain.Project, 0, limit+1)
	for rows.Next() {
		var item domain.Project
		var createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &item.ProjectType, &item.RepositoryIdentity, &item.DefaultWorkspaceID, &item.DefaultBranch, &item.KnowledgePolicy, &item.KnowledgeRevision, &item.KnowledgeState, &createdAt, &updatedAt); err != nil {
			return nil, false, err
		}
		item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	return items, hasMore, nil
}

func (s *Store) Project(ctx context.Context, id string) (domain.Project, error) {
	var item domain.Project
	var createdAt, updatedAt string
	err := s.db.QueryRowContext(ctx, `SELECT id,name,description,project_type,repository_identity,default_workspace_id,default_branch,knowledge_policy,knowledge_revision,knowledge_state,created_at,updated_at FROM projects WHERE id=?`, id).
		Scan(&item.ID, &item.Name, &item.Description, &item.ProjectType, &item.RepositoryIdentity, &item.DefaultWorkspaceID, &item.DefaultBranch, &item.KnowledgePolicy, &item.KnowledgeRevision, &item.KnowledgeState, &createdAt, &updatedAt)
	item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return item, err
}

func (s *Store) UpdateProject(ctx context.Context, item domain.Project) error {
	item.UpdatedAt = s.sharedTimeVersion(ctx, "project", item.ID, item.UpdatedAt)
	_, err := s.db.ExecContext(ctx, `
		UPDATE projects SET name=?,description=?,project_type=?,repository_identity=?,default_branch=?,knowledge_policy=?,updated_at=? WHERE id=?`,
		item.Name, item.Description, item.ProjectType, item.RepositoryIdentity, item.DefaultBranch, item.KnowledgePolicy,
		timeString(item.UpdatedAt), item.ID,
	)
	return err
}

func (s *Store) CreateWorkspace(ctx context.Context, item domain.Workspace) error {
	if _, ok := onboardingClaim(ctx, "workspace"); ok {
		return s.inClaimTx(ctx, "workspace", item.ID, func(tx *sql.Tx) error { return insertWorkspace(ctx, tx, item) })
	}
	return insertWorkspace(ctx, s.db, item)
}

func insertWorkspace(ctx context.Context, exec snapshotExecer, item domain.Workspace) error {
	_, err := exec.ExecContext(ctx, `
		INSERT INTO workspaces(
			id,project_id,name,locality,transport,root_path,ssh_host,ssh_user,ssh_port,ssh_auth,
			ssh_credential_ref,ssh_password_configured,distro,platform,health,
			capabilities_json,repository_json,last_detected_at,created_at,updated_at
			,owner_device_id,read_only,source_workspace_id,agent_api_mode,agent_api_url,
			agent_api_resolved_url,agent_api_status,agent_api_error,agent_api_migration_note,agent_api_last_checked_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.ProjectID, item.Name, item.Locality, item.Transport, item.RootPath,
		item.SSHHost, item.SSHUser, item.SSHPort, item.SSHAuth, item.SSHCredentialRef,
		boolInt(item.SSHPasswordConfigured), item.Distro, item.Platform, item.Health,
		encodeJSON(item.Capabilities), encodeJSON(item.Repository), timeString(item.LastDetectedAt),
		timeString(item.CreatedAt), timeString(item.UpdatedAt), item.OwnerDeviceID, boolInt(item.ReadOnly), item.SourceWorkspaceID,
		normalizeWorkspaceAgentAPIMode(item.AgentAPIMode), item.AgentAPIURL, item.AgentAPIResolvedURL,
		workspaceAgentAPIStatus(item.AgentAPIStatus), item.AgentAPIError, item.AgentAPIMigrationNote, timeString(item.AgentAPILastCheckedAt),
	)
	return err
}

func scanWorkspace(scanner interface{ Scan(...any) error }) (domain.Workspace, error) {
	var item domain.Workspace
	var capabilities, repository, detectedAt, createdAt, updatedAt, agentAPICheckedAt string
	err := scanner.Scan(
		&item.ID, &item.ProjectID, &item.Name, &item.Locality, &item.Transport, &item.RootPath,
		&item.SSHHost, &item.SSHUser, &item.SSHPort, &item.SSHAuth, &item.SSHCredentialRef,
		&item.SSHPasswordConfigured, &item.Distro, &item.Platform, &item.Health,
		&capabilities, &repository, &detectedAt, &createdAt, &updatedAt, &item.OwnerDeviceID, &item.ReadOnly, &item.SourceWorkspaceID,
		&item.AgentAPIMode, &item.AgentAPIURL, &item.AgentAPIResolvedURL, &item.AgentAPIStatus, &item.AgentAPIError,
		&item.AgentAPIMigrationNote, &agentAPICheckedAt,
	)
	item.Capabilities = decodeJSON(capabilities, map[string]any{})
	item.Repository = decodeJSON(repository, map[string]any{})
	item.LastDetectedAt = parseTime(detectedAt)
	item.AgentAPILastCheckedAt = parseTime(agentAPICheckedAt)
	item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return item, err
}

const workspaceColumns = `id,project_id,name,locality,transport,root_path,ssh_host,ssh_user,ssh_port,ssh_auth,ssh_credential_ref,ssh_password_configured,distro,platform,health,capabilities_json,repository_json,last_detected_at,created_at,updated_at,owner_device_id,read_only,source_workspace_id,agent_api_mode,agent_api_url,agent_api_resolved_url,agent_api_status,agent_api_error,agent_api_migration_note,agent_api_last_checked_at`

func (s *Store) Workspace(ctx context.Context, id string) (domain.Workspace, error) {
	return scanWorkspace(s.db.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM workspaces WHERE id=?`, id))
}

func (s *Store) ListWorkspaces(ctx context.Context, projectID string) ([]domain.Workspace, error) {
	query := `SELECT ` + workspaceColumns + ` FROM workspaces`
	args := []any{}
	if projectID != "" {
		query += ` WHERE project_id=?`
		args = append(args, projectID)
	}
	query += ` ORDER BY created_at DESC,id DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Workspace{}
	for rows.Next() {
		item, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) UpdateWorkspaceDetection(ctx context.Context, item domain.Workspace) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE workspaces SET platform=?,health=?,capabilities_json=?,repository_json=?,last_detected_at=?,updated_at=?,
			agent_api_resolved_url=?,agent_api_status=?,agent_api_error=?,agent_api_migration_note=?,agent_api_last_checked_at=?
		WHERE id=?`,
		item.Platform, item.Health, encodeJSON(item.Capabilities), encodeJSON(item.Repository),
		timeString(item.LastDetectedAt), timeString(item.UpdatedAt), item.AgentAPIResolvedURL,
		workspaceAgentAPIStatus(item.AgentAPIStatus), item.AgentAPIError, item.AgentAPIMigrationNote,
		timeString(item.AgentAPILastCheckedAt), item.ID,
	)
	return err
}

func (s *Store) UpsertModel(ctx context.Context, item domain.Model) error {
	item.UpdatedAt = s.sharedTimeVersion(ctx, "model", item.ID, item.UpdatedAt)
	if item.Source == "" {
		item.Source = domain.ModelSourceProvider
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO models(id,display_name,provider_id,source,codex_account_id,backend,wire_model,wire_api,context_window,max_output_tokens,auto_compact_window,default_effort,capabilities_json,default_env_group_id,created_at,updated_at,deleted_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'')
		ON CONFLICT(id) DO UPDATE SET
			display_name=excluded.display_name,provider_id=excluded.provider_id,source=excluded.source,
			codex_account_id=excluded.codex_account_id,backend=excluded.backend,
			wire_model=excluded.wire_model,wire_api=excluded.wire_api,context_window=excluded.context_window,
			max_output_tokens=excluded.max_output_tokens,auto_compact_window=excluded.auto_compact_window,
			default_effort=excluded.default_effort,
			capabilities_json=excluded.capabilities_json,default_env_group_id=excluded.default_env_group_id,
			updated_at=excluded.updated_at,deleted_at=''`,
		item.ID, item.DisplayName, item.ProviderID, item.Source, item.CodexAccountID, item.Backend, item.WireModel, item.WireAPI,
		item.ContextWindow, item.MaxOutputTokens, item.AutoCompactWindow, item.DefaultEffort, encodeJSON(item.Capabilities),
		item.DefaultEnvGroupID, timeString(item.CreatedAt), timeString(item.UpdatedAt),
	)
	return err
}

func (s *Store) ListModels(ctx context.Context) ([]domain.Model, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id,m.display_name,m.provider_id,COALESCE(NULLIF(p.name,''),m.provider_id),m.source,m.codex_account_id,
		       m.backend,m.wire_model,m.wire_api,m.context_window,m.max_output_tokens,m.auto_compact_window,m.default_effort,
		       m.capabilities_json,m.default_env_group_id,m.created_at,m.updated_at
		FROM models m LEFT JOIN providers p ON p.id=m.provider_id
		WHERE m.deleted_at=''
		ORDER BY COALESCE(NULLIF(p.name,''),m.provider_id),m.display_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Model{}
	for rows.Next() {
		var item domain.Model
		var capabilities, createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.DisplayName, &item.ProviderID, &item.ProviderName, &item.Source, &item.CodexAccountID, &item.Backend, &item.WireModel, &item.WireAPI, &item.ContextWindow, &item.MaxOutputTokens, &item.AutoCompactWindow, &item.DefaultEffort, &capabilities, &item.DefaultEnvGroupID, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		item.Capabilities = decodeJSON(capabilities, map[string]any{})
		item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) Model(ctx context.Context, id string) (domain.Model, error) {
	var item domain.Model
	var capabilities, createdAt, updatedAt string
	err := s.db.QueryRowContext(ctx, `
		SELECT m.id,m.display_name,m.provider_id,COALESCE(NULLIF(p.name,''),m.provider_id),m.source,m.codex_account_id,
		       m.backend,m.wire_model,m.wire_api,m.context_window,m.max_output_tokens,m.auto_compact_window,m.default_effort,
		       m.capabilities_json,m.default_env_group_id,m.created_at,m.updated_at
		FROM models m LEFT JOIN providers p ON p.id=m.provider_id
		WHERE m.id=? AND m.deleted_at=''`, id).
		Scan(&item.ID, &item.DisplayName, &item.ProviderID, &item.ProviderName, &item.Source, &item.CodexAccountID, &item.Backend, &item.WireModel, &item.WireAPI, &item.ContextWindow, &item.MaxOutputTokens, &item.AutoCompactWindow, &item.DefaultEffort, &capabilities, &item.DefaultEnvGroupID, &createdAt, &updatedAt)
	item.Capabilities = decodeJSON(capabilities, map[string]any{})
	item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return item, err
}

// ModelProviderAndEnvGroup returns the identity needed to decide whether a DSH
// Session can survive a model switch. Unlike Model, it also works for a
// soft-deleted model retained by historical Backend Sessions.
func (s *Store) ModelProviderAndEnvGroup(ctx context.Context, id string) (string, string, error) {
	var providerID, envGroupID string
	err := s.db.QueryRowContext(ctx, `
		SELECT provider_id,default_env_group_id FROM models WHERE id=?`, id).
		Scan(&providerID, &envGroupID)
	return providerID, envGroupID, err
}

func (s *Store) UpsertEnvGroup(ctx context.Context, item domain.EnvGroup) error {
	item.Revision = s.sharedNumericVersion(ctx, "env_group", item.ID, item.Revision)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO env_groups(id,name,provider_id,backend,revision,environment_json,secret_names_json,secret_configured,created_at,updated_at,deleted_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,'')
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name,provider_id=excluded.provider_id,backend=excluded.backend,revision=excluded.revision,
			environment_json=excluded.environment_json,secret_names_json=excluded.secret_names_json,
			secret_configured=excluded.secret_configured,updated_at=excluded.updated_at,deleted_at=''`,
		item.ID, item.Name, item.ProviderID, item.Backend, item.Revision, encodeJSON(item.Environment),
		encodeJSON(item.SecretRefs), item.SecretConfigured, timeString(item.CreatedAt), timeString(item.UpdatedAt),
	)
	return err
}

func (s *Store) ListEnvGroups(ctx context.Context) ([]domain.EnvGroup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,provider_id,backend,revision,environment_json,secret_names_json,secret_configured,created_at,updated_at FROM env_groups WHERE deleted_at='' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.EnvGroup{}
	for rows.Next() {
		var item domain.EnvGroup
		var environment, secretNames, createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.Name, &item.ProviderID, &item.Backend, &item.Revision, &environment, &secretNames, &item.SecretConfigured, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		item.Environment = decodeJSON(environment, map[string]string{})
		item.SecretRefs = decodeJSON(secretNames, map[string]string{})
		item.SecretNames = sortedKeys(item.SecretRefs)
		item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) EnvGroup(ctx context.Context, id string) (domain.EnvGroup, error) {
	var item domain.EnvGroup
	var environment, secretNames, createdAt, updatedAt string
	err := s.db.QueryRowContext(ctx, `SELECT id,name,provider_id,backend,revision,environment_json,secret_names_json,secret_configured,created_at,updated_at FROM env_groups WHERE id=?`, id).
		Scan(&item.ID, &item.Name, &item.ProviderID, &item.Backend, &item.Revision, &environment, &secretNames, &item.SecretConfigured, &createdAt, &updatedAt)
	item.Environment = decodeJSON(environment, map[string]string{})
	item.SecretRefs = decodeJSON(secretNames, map[string]string{})
	item.SecretNames = sortedKeys(item.SecretRefs)
	item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return item, err
}

func (s *Store) UpsertProvider(ctx context.Context, item domain.Provider) error {
	item.UpdatedAt = s.sharedTimeVersion(ctx, "provider", item.ID, item.UpdatedAt)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO providers(id,name,base_url,anthropic_base_url,auth_style,credential_ref,credential_configured,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name,base_url=excluded.base_url,anthropic_base_url=excluded.anthropic_base_url,
			auth_style=excluded.auth_style,
			credential_ref=excluded.credential_ref,credential_configured=excluded.credential_configured,
			updated_at=excluded.updated_at,deleted_at=''`,
		item.ID, item.Name, item.BaseURL, item.AnthropicBaseURL, item.AuthStyle, item.CredentialRef,
		boolInt(item.CredentialConfigured), timeString(item.CreatedAt), timeString(item.UpdatedAt),
	)
	return err
}

func scanProvider(scanner interface{ Scan(...any) error }) (domain.Provider, error) {
	var item domain.Provider
	var configured, createdAt, updatedAt string
	err := scanner.Scan(&item.ID, &item.Name, &item.BaseURL, &item.AnthropicBaseURL, &item.AuthStyle, &item.CredentialRef, &configured, &createdAt, &updatedAt)
	item.CredentialConfigured = configured == "1"
	item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
	return item, err
}

func (s *Store) ListProviders(ctx context.Context) ([]domain.Provider, error) {
	// The official runtimes are addressed by sentinel ids rather than by rows, so
	// they are not providers the operator can pick or edit.
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,base_url,anthropic_base_url,auth_style,credential_ref,credential_configured,created_at,updated_at FROM providers WHERE deleted_at='' AND id NOT IN (?,?,?) ORDER BY name`,
		domain.OfficialCodexProviderID, domain.OfficialClaudeProviderID, domain.AgyNativeProviderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Provider{}
	for rows.Next() {
		item, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) Provider(ctx context.Context, id string) (domain.Provider, error) {
	// Older builds could backfill this row. Keep the runtime references intact
	// and prevent provider administration from remapping or deleting its models.
	if id == domain.AgyNativeProviderID {
		return domain.Provider{}, sql.ErrNoRows
	}
	return scanProvider(s.db.QueryRowContext(ctx, `SELECT id,name,base_url,anthropic_base_url,auth_style,credential_ref,credential_configured,created_at,updated_at FROM providers WHERE id=? AND deleted_at=''`, id))
}

func (s *Store) DeleteProvider(ctx context.Context, id string) error {
	item, err := s.Provider(ctx, id)
	if err != nil {
		return err
	}
	models, err := s.ListModels(ctx)
	if err != nil {
		return err
	}
	for _, model := range models {
		if model.ProviderID != id {
			continue
		}
		if err := s.DeleteModel(ctx, model.ID); err != nil {
			return err
		}
	}
	_, err = s.deleteSharedObject(ctx, "provider", id, timeString(item.UpdatedAt), time.Now().UTC())
	return err
}

// RemapProvider moves models and env groups from one provider id to another
// (used when a provider's name/base_url changes and its derived id changes),
// rewriting the AHA_PROVIDER_ID env var stored in codex env groups.
func (s *Store) RemapProvider(ctx context.Context, oldID, newID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE models SET provider_id=? WHERE provider_id=?`, newID, oldID); err != nil {
		return err
	}
	groups, err := s.ListEnvGroups(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, group := range groups {
		if group.ProviderID != oldID {
			continue
		}
		if group.Environment["AHA_PROVIDER_ID"] == oldID {
			group.Environment["AHA_PROVIDER_ID"] = newID
		}
		group.ProviderID = newID
		group.UpdatedAt = now
		if err := s.UpsertEnvGroup(ctx, group); err != nil {
			return err
		}
	}
	return nil
}

// UpdateWorkspaceConfig updates the connection/identity fields of a workspace
// and resets detection state so the workspace is re-detected after an edit.
func (s *Store) UpdateWorkspaceConfig(ctx context.Context, item domain.Workspace) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	previous, err := scanWorkspace(tx.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM workspaces WHERE id=?`, item.ID))
	if err != nil {
		return err
	}
	if previous.Transport != item.Transport || previous.RootPath != item.RootPath || previous.Distro != item.Distro ||
		previous.SSHHost != item.SSHHost || previous.SSHUser != item.SSHUser || previous.SSHPort != item.SSHPort {
		if err := resetManagedTasksAfterWorkspaceHostEditTx(ctx, tx, previous, item.UpdatedAt); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE workspaces SET
			name=?,locality=?,transport=?,root_path=?,ssh_host=?,ssh_user=?,ssh_port=?,ssh_auth=?,
			ssh_credential_ref=?,ssh_password_configured=?,distro=?,agent_api_mode=?,agent_api_url=?,
			agent_api_migration_note=?,
			platform='',health='unknown',capabilities_json='{}',repository_json='{}',last_detected_at='',
			agent_api_resolved_url='',agent_api_status='unknown',agent_api_error='',agent_api_last_checked_at='',updated_at=?
		WHERE id=?`,
		item.Name, item.Locality, item.Transport, item.RootPath, item.SSHHost, item.SSHUser, item.SSHPort,
		item.SSHAuth, item.SSHCredentialRef, boolInt(item.SSHPasswordConfigured), item.Distro,
		normalizeWorkspaceAgentAPIMode(item.AgentAPIMode), item.AgentAPIURL, item.AgentAPIMigrationNote,
		timeString(item.UpdatedAt), item.ID,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func normalizeWorkspaceAgentAPIMode(value string) string {
	switch strings.TrimSpace(value) {
	case "manual":
		return "manual"
	default:
		// "global" was a third way to say "inherit"; automatic selection already
		// covers it, and leaving it in new rows would keep a dead value alive.
		return "auto"
	}
}

func workspaceAgentAPIStatus(value string) string {
	switch strings.TrimSpace(value) {
	case "ready", "error":
		return strings.TrimSpace(value)
	default:
		return "unknown"
	}
}

func (s *Store) DeleteModel(ctx context.Context, id string) error {
	item, err := s.Model(ctx, id)
	if err != nil {
		return err
	}
	_, err = s.deleteSharedObject(ctx, "model", id, timeString(item.UpdatedAt), time.Now().UTC())
	return err
}

// ModelDeleteCleanup reports side effects a model delete produced so the caller
// can drop per-env secrets (the secret store is outside SQLite) and audit the
// change. Provider credentials are deliberately not included: they are shared
// by every model of the provider and survive a model delete.
type ModelDeleteCleanup struct {
	DeletedModelIDs    []string
	DeletedEnvGroupIDs []string
	SecretRefs         []string
}

// DeleteModels removes every requested model in one transaction and then
// removes the Env Groups/secret refs that no remaining model uses. It validates
// the whole set first: if any ID is unknown or already deleted, nothing is
// changed, so an approved batch delete can never partially succeed.
//
// The env group decision is a set operation after the whole batch is gone: a
// group shared by several models in the batch is deleted only when the last of
// them was deleted. Groups still referenced by another model or by a historical
// runtime snapshot stay, matching the single-model DELETE path.
func (s *Store) DeleteModels(ctx context.Context, ids []string) (ModelDeleteCleanup, error) {
	cleanup := ModelDeleteCleanup{}
	normalized := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		normalized = append(normalized, id)
	}
	if len(normalized) == 0 {
		return cleanup, fmt.Errorf("至少选择一个模型")
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return cleanup, err
	}
	defer tx.Rollback()
	type modelRow struct {
		id         string
		updatedAt  string
		envGroupID string
	}
	rows := make([]modelRow, 0, len(normalized))
	missing := []string{}
	for _, id := range normalized {
		var item modelRow
		err := tx.QueryRowContext(ctx, `SELECT updated_at, default_env_group_id FROM models WHERE id=? AND deleted_at=''`, id).
			Scan(&item.updatedAt, &item.envGroupID)
		if err == sql.ErrNoRows {
			missing = append(missing, id)
			continue
		}
		if err != nil {
			return cleanup, err
		}
		item.id = id
		rows = append(rows, item)
	}
	if len(missing) > 0 {
		return cleanup, fmt.Errorf("模型不存在或已被删除：%s", strings.Join(missing, "、"))
	}
	envCandidates := make([]string, 0, len(rows))
	seenEnv := map[string]bool{}
	for _, row := range rows {
		if row.envGroupID == "" || seenEnv[row.envGroupID] {
			continue
		}
		seenEnv[row.envGroupID] = true
		envCandidates = append(envCandidates, row.envGroupID)
	}
	for _, row := range rows {
		affected, err := deleteSharedRow(ctx, tx, "model", row.id, now)
		if err != nil {
			return cleanup, err
		}
		if affected != 1 {
			return cleanup, fmt.Errorf("模型不存在或已被删除：%s", row.id)
		}
		version := row.updatedAt
		if version == "" {
			version = timeString(now)
		}
		if err := insertSyncTombstone(ctx, tx, domain.SyncTombstone{
			ObjectType: "model", ObjectID: row.id, Version: version, DeletedAt: now,
			SyncKey: fmt.Sprintf("tombstone:v1:model:%s:%d", row.id, now.UnixNano()),
		}); err != nil {
			return cleanup, err
		}
		cleanup.DeletedModelIDs = append(cleanup.DeletedModelIDs, row.id)
	}
	secretSeen := map[string]bool{}
	for _, envID := range envCandidates {
		referenced, err := txQueryExists(ctx, tx, `SELECT EXISTS(SELECT 1 FROM models WHERE default_env_group_id=? AND deleted_at='')`, envID)
		if err != nil {
			return cleanup, err
		}
		if referenced {
			continue
		}
		inUse, err := txQueryExists(ctx, tx, `SELECT EXISTS(
			SELECT 1 FROM runtime_config_snapshots snapshot
			WHERE snapshot.env_group_id=? AND (
				EXISTS(SELECT 1 FROM tasks WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM task_agents WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id=snapshot.id)
			))`, envID)
		if err != nil {
			return cleanup, err
		}
		if inUse {
			continue
		}
		var revision int
		var secretNames string
		err = tx.QueryRowContext(ctx, `SELECT revision, secret_names_json FROM env_groups WHERE id=? AND deleted_at=''`, envID).
			Scan(&revision, &secretNames)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return cleanup, err
		}
		affected, err := deleteSharedRow(ctx, tx, "env_group", envID, now)
		if err != nil {
			return cleanup, err
		}
		if affected != 1 {
			continue
		}
		if err := insertSyncTombstone(ctx, tx, domain.SyncTombstone{
			ObjectType: "env_group", ObjectID: envID, Version: strconv.Itoa(revision), DeletedAt: now,
			SyncKey: fmt.Sprintf("tombstone:v1:env_group:%s:%d", envID, now.UnixNano()),
		}); err != nil {
			return cleanup, err
		}
		cleanup.DeletedEnvGroupIDs = append(cleanup.DeletedEnvGroupIDs, envID)
		for _, ref := range decodeJSON(secretNames, map[string]string{}) {
			if strings.HasPrefix(ref, "env/") && !secretSeen[ref] {
				secretSeen[ref] = true
				cleanup.SecretRefs = append(cleanup.SecretRefs, ref)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return ModelDeleteCleanup{}, err
	}
	return cleanup, nil
}

func txQueryExists(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, query, args...).Scan(&exists)
	return exists, err
}

func (s *Store) DeleteEnvGroup(ctx context.Context, id string) error {
	item, err := s.EnvGroup(ctx, id)
	if err != nil {
		return err
	}
	var deletedAt string
	if err := s.db.QueryRowContext(ctx, `SELECT deleted_at FROM env_groups WHERE id=?`, id).Scan(&deletedAt); err == nil && deletedAt != "" {
		return nil
	}
	blockers, err := s.envGroupReferenceBlockers(ctx, id)
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		return fmt.Errorf("Env Group 仍被引用：%s", strings.Join(blockers, "、"))
	}
	// Historical runtime snapshots keep the env group row due to the foreign key.
	// Mark it deleted so every list/selector hides it while immutable history
	// remains readable; sync uses the tombstone returned by deleteSharedObject.
	_, err = s.deleteSharedObject(ctx, "env_group", id, strconv.Itoa(item.Revision), time.Now().UTC())
	return err
}

// envGroupReferenceBlockers lists only references that still need the env group.
// Historical Turns are allowed: their runtime snapshots keep the logical row for
// referential integrity, while the deleted row disappears from every selector.
func (s *Store) envGroupReferenceBlockers(ctx context.Context, id string) ([]string, error) {
	var blockers []string
	rows, err := s.db.QueryContext(ctx, `SELECT display_name FROM models WHERE default_env_group_id=? AND deleted_at='' ORDER BY display_name`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		blockers = append(blockers, "模型 "+name)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT t.code,t.title FROM tasks t JOIN runtime_config_snapshots snapshot ON t.runtime_config_snapshot_id=snapshot.id WHERE snapshot.env_group_id=? ORDER BY t.created_at`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var code, title string
		if err := rows.Scan(&code, &title); err != nil {
			rows.Close()
			return nil, err
		}
		label := code
		if label == "" {
			label = title
		}
		blockers = append(blockers, "Task "+label)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT agent.task_id,agent.agent_id FROM task_agents agent JOIN runtime_config_snapshots snapshot ON agent.runtime_config_snapshot_id=snapshot.id WHERE snapshot.env_group_id=? ORDER BY agent.task_id,agent.agent_id`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var taskID, agentID string
		if err := rows.Scan(&taskID, &agentID); err != nil {
			rows.Close()
			return nil, err
		}
		blockers = append(blockers, "Agent "+taskID+"/"+agentID)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT turn.id FROM turns turn JOIN runtime_config_snapshots snapshot ON turn.runtime_config_snapshot_id=snapshot.id WHERE snapshot.env_group_id=? AND turn.status NOT IN ('succeeded','failed','interrupted','blocked','cancelled') ORDER BY turn.queued_at`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var turnID string
		if err := rows.Scan(&turnID); err != nil {
			rows.Close()
			return nil, err
		}
		blockers = append(blockers, "进行中 Turn "+turnID)
	}
	rows.Close()
	return blockers, nil
}

func (s *Store) DeleteWorkspace(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.DeleteMailBindingsForScopeInTx(ctx, tx, domain.MailBindingScopeWorkspace, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM workspaces WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	item, err := s.Project(ctx, id)
	if err != nil {
		return err
	}
	libraries, err := s.ListKnowledgeLibraries(ctx)
	if err != nil {
		return err
	}
	for _, library := range libraries {
		if library.BoundProjectID == id {
			if _, err := s.UnbindKnowledgeLibrary(ctx, library.ID); err != nil {
				return err
			}
		}
	}
	_, err = s.deleteSharedObject(ctx, "project", id, timeString(item.UpdatedAt), time.Now().UTC())
	return err
}

func (s *Store) ModelInUse(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM runtime_config_snapshots snapshot
			WHERE snapshot.model_id=? AND (
				EXISTS(SELECT 1 FROM tasks WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM task_agents WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id=snapshot.id)
			)
		) OR EXISTS(SELECT 1 FROM backend_sessions WHERE model_id=?)`, id, id).Scan(&exists)
	return exists, err
}

func (s *Store) EnvGroupInUse(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM runtime_config_snapshots snapshot
			WHERE snapshot.env_group_id=? AND (
				EXISTS(SELECT 1 FROM tasks WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM task_agents WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id=snapshot.id)
			)
		)`, id).Scan(&exists)
	return exists, err
}

// BackfillProviders creates provider rows for existing env groups that predate
// the providers table (legacy AHA imports). Returns the number created.

// BackfillProviders creates provider rows for existing env groups that predate
// the providers table (legacy AHA imports). Returns the number created.
func (s *Store) BackfillProviders(ctx context.Context) (int, error) {
	envGroups, err := s.ListEnvGroups(ctx)
	if err != nil {
		return 0, err
	}
	// Deleted providers must still count as known here. Their tombstoned rows
	// remain because historical runtime snapshots can reference an env group, and
	// recreating the provider from that group would make deletion non-durable.
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM providers`)
	if err != nil {
		return 0, err
	}
	existing := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		existing[id] = true
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	count := 0
	seen := make(map[string]bool)
	for _, group := range envGroups {
		id := group.ProviderID
		// An official runtime is addressed by a sentinel, not by a provider row:
		// its env group carries no endpoint or credential, because the run uses
		// the operator's own login. Backfilling one would list a provider nobody
		// configured, and since this runs at every start, deleting it would not
		// stick either.
		if id == "" || id == "stub" || id == domain.OfficialCodexProviderID || id == domain.OfficialClaudeProviderID || id == domain.AgyNativeProviderID || existing[id] || seen[id] {
			continue
		}
		seen[id] = true
		name := id
		if index := strings.LastIndex(group.Name, " / "); index > 0 {
			name = group.Name[:index]
		}
		item := domain.Provider{
			ID: id, Name: name, BaseURL: group.Environment["OPENAI_BASE_URL"],
			AuthStyle: "auto", CredentialRef: group.SecretRefs["OPENAI_API_KEY"],
			CredentialConfigured: group.SecretConfigured, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.UpsertProvider(ctx, item); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// snapshotExecer is the slice of *sql.DB and *sql.Tx the snapshot insert needs,
// so a Task created inside a transaction writes the same columns as a standalone
// insert. Keeping one column list matters: this insert lived in two places, and
// the copy in CreateTaskWithSnapshot silently stopped at proxy_enabled.
type snapshotExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertRuntimeSnapshot(ctx context.Context, exec snapshotExecer, item domain.RuntimeConfigSnapshot) error {
	if item.AccountMode == "" {
		item.AccountMode = domain.LegacyRuntimeAccountMode(item.EnvGroupID, item.CodexAccountID, item.AgyAccountID, item.ClaudeAccountID)
	}
	_, err := exec.ExecContext(ctx, `
		INSERT INTO runtime_config_snapshots(id,workspace_id,backend,backend_version,model_id,wire_model,env_group_id,env_group_revision,codex_account_id,agy_account_id,claude_account_id,account_mode,proxy_enabled,reasoning_effort,fast_mode,stream_input,stream_idle_timeout_ms,stream_max_retries,permissions_json,fallback,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.WorkspaceID, item.Backend, item.BackendVersion, item.ModelID, item.WireModel,
		item.EnvGroupID, item.EnvGroupRevision, item.CodexAccountID, item.AgyAccountID, item.ClaudeAccountID, item.AccountMode, boolInt(item.ProxyEnabled), item.ReasoningEffort, boolInt(item.FastMode),
		boolInt(item.StreamInput), item.StreamIdleTimeoutMS, item.StreamMaxRetries, item.PermissionsJSON, boolInt(item.Fallback), timeString(item.CreatedAt),
	)
	return err
}

func (s *Store) CreateRuntimeSnapshot(ctx context.Context, item domain.RuntimeConfigSnapshot) error {
	return insertRuntimeSnapshot(ctx, s.db, item)
}

func sortedKeys(values map[string]string) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

func (s *Store) RuntimeSnapshot(ctx context.Context, id string) (domain.RuntimeConfigSnapshot, error) {
	var item domain.RuntimeConfigSnapshot
	var createdAt string
	err := s.db.QueryRowContext(ctx, `SELECT id,workspace_id,backend,backend_version,model_id,wire_model,env_group_id,env_group_revision,codex_account_id,agy_account_id,claude_account_id,account_mode,proxy_enabled,reasoning_effort,fast_mode,stream_input,stream_idle_timeout_ms,stream_max_retries,permissions_json,fallback,created_at FROM runtime_config_snapshots WHERE id=?`, id).
		Scan(&item.ID, &item.WorkspaceID, &item.Backend, &item.BackendVersion, &item.ModelID, &item.WireModel, &item.EnvGroupID, &item.EnvGroupRevision, &item.CodexAccountID, &item.AgyAccountID, &item.ClaudeAccountID, &item.AccountMode, &item.ProxyEnabled, &item.ReasoningEffort, &item.FastMode, &item.StreamInput, &item.StreamIdleTimeoutMS, &item.StreamMaxRetries, &item.PermissionsJSON, &item.Fallback, &createdAt)
	item.CreatedAt = parseTime(createdAt)
	return item, err
}

// RuntimeSnapshotsByIDs resolves runtime metadata for list-level aggregation
// without issuing one query per turn snapshot.
func (s *Store) RuntimeSnapshotsByIDs(ctx context.Context, ids []string) (map[string]domain.RuntimeConfigSnapshot, error) {
	result := make(map[string]domain.RuntimeConfigSnapshot, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,workspace_id,backend,backend_version,model_id,wire_model,env_group_id,env_group_revision,codex_account_id,agy_account_id,claude_account_id,account_mode,proxy_enabled,reasoning_effort,fast_mode,stream_input,stream_idle_timeout_ms,stream_max_retries,permissions_json,fallback,created_at FROM runtime_config_snapshots WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.RuntimeConfigSnapshot
		var createdAt string
		if err := rows.Scan(&item.ID, &item.WorkspaceID, &item.Backend, &item.BackendVersion, &item.ModelID, &item.WireModel, &item.EnvGroupID, &item.EnvGroupRevision, &item.CodexAccountID, &item.AgyAccountID, &item.ClaudeAccountID, &item.AccountMode, &item.ProxyEnabled, &item.ReasoningEffort, &item.FastMode, &item.StreamInput, &item.StreamIdleTimeoutMS, &item.StreamMaxRetries, &item.PermissionsJSON, &item.Fallback, &createdAt); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(createdAt)
		result[item.ID] = item
	}
	return result, rows.Err()
}

func isNotFound(err error) bool {
	return err == sql.ErrNoRows
}

func wrapNotFound(name string, err error) error {
	if isNotFound(err) {
		return fmt.Errorf("%s not found: %w", name, err)
	}
	return err
}
