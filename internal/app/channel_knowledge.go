package app

import (
	"context"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
)

func (s *Service) vaultProjectRootEntry(ctx context.Context, projectID string) (domain.KnowledgeEntry, error) {
	projectID = strings.TrimSpace(projectID)
	var entry domain.KnowledgeEntry
	err := s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		if !reader.IndexReady() || strings.TrimSpace(reader.Manifest().Projects[projectID]) == "" {
			return knowledgevault.ErrReaderNotReady
		}
		entries, err := reader.Entries(ctx, "project", projectID)
		if err != nil {
			return err
		}
		for _, item := range entries {
			if !item.IsIndex {
				continue
			}
			mapped, ok := mapVaultKnowledgeEntry(item)
			if !ok {
				continue
			}
			entry = mapped
			return nil
		}
		return nil
	})
	return entry, err
}

// channelAllowedKnowledge is the single read path for channel knowledge.
// The private chat is the verified bound Owner and is never scoped: it reads
// global plus every ready project space, like an unrestricted Task. The group
// digital human reads only what its own group selected (channelGroupKnowledge):
// the project knowledge of its read-only business Workspace, never global.
// Each source is resolved by its current read source, so a vault read failure
// aborts the read instead of returning legacy rows.
func (s *Service) channelAllowedKnowledge(ctx context.Context, instanceID, endpointKind, conversationID string) ([]domain.KnowledgeEntry, error) {
	if endpointKind == domain.ChannelEndpointAssistantDM {
		return s.channelDmKnowledge(ctx)
	}
	return s.channelGroupKnowledge(ctx, instanceID, conversationID)
}

// channelDmKnowledge implements the private-chat rule. The DM is the verified
// bound Owner, so channel bindings never restrict it: it reads global plus
// every ready project space. Channel and system hosts are infrastructure rather
// than knowledge sources and stay excluded; a dedicated library is only
// included once its space is ready and has an indexed root.
func (s *Service) channelDmKnowledge(ctx context.Context) ([]domain.KnowledgeEntry, error) {
	result := []domain.KnowledgeEntry{}
	seen := map[string]bool{}
	appendEntries := func(entries []domain.KnowledgeEntry) {
		appendUniqueKnowledgeEntries(&result, seen, entries)
	}
	global, err := s.channelScopeEntries(ctx, "global", "")
	if err != nil {
		return nil, err
	}
	appendEntries(global)
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	// A per-project KnowledgePolicy=disabled is deliberately not consulted: the
	// private chat is the Owner's all-knowledge view, and the legacy "all" rule
	// never filtered by that policy either.
	for _, project := range projects {
		switch project.ProjectType {
		case "channel", "system":
			continue
		}
		// Only a vault-routed space has a lifecycle gate. A v142-era legacy
		// project can still be uninitialized while the vault is off (startup
		// reconciliation returns early), and the old "all" read included it; a
		// ready-state check here would silently drop every upgraded project.
		if s.readSourceIsVault("project", project.ID) {
			if project.KnowledgeState != domain.KnowledgeStateReady {
				continue
			}
			if project.ProjectType == "knowledge" {
				root, rootErr := s.vaultProjectRootEntry(ctx, project.ID)
				if rootErr != nil {
					return nil, vaultReadFailure("project", project.ID, rootErr)
				}
				if strings.TrimSpace(root.ID) == "" {
					continue
				}
			}
		}
		entries, sourceErr := s.channelScopeEntries(ctx, "project", project.ID)
		if sourceErr != nil {
			return nil, sourceErr
		}
		appendEntries(entries)
	}
	return result, nil
}

// appendUniqueKnowledgeEntries appends entries that have not been seen yet.
// Both knowledge sources use globally unique IDs, but the channel read paths
// merge global, project and grant subtrees, so the guard is what keeps a
// repeated ID from being served twice.
func appendUniqueKnowledgeEntries(result *[]domain.KnowledgeEntry, seen map[string]bool, entries []domain.KnowledgeEntry) {
	for _, entry := range entries {
		if strings.TrimSpace(entry.ID) == "" || seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		*result = append(*result, entry)
	}
}

// channelScopeEntries returns the verified entries of one scope from the
// source that currently owns it.
func (s *Service) channelScopeEntries(ctx context.Context, scope, projectID string) ([]domain.KnowledgeEntry, error) {
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "global" {
		active, _, vault, err := s.readVaultGlobalKnowledge(ctx)
		if err != nil {
			return nil, err
		}
		if vault {
			return filterChannelKnowledge(active), nil
		}
		entries, err := s.store.ListKnowledge(ctx, "global", "", nil)
		if err != nil {
			return nil, err
		}
		return filterChannelKnowledge(entries), nil
	}
	snapshot, vault, err := s.readVaultProjectKnowledge(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if vault {
		return filterChannelKnowledge(snapshot.Project), nil
	}
	entries, err := s.store.ListKnowledge(ctx, "project", projectID, nil)
	if err != nil {
		return nil, err
	}
	return filterChannelKnowledge(entries), nil
}

func filterChannelKnowledge(entries []domain.KnowledgeEntry) []domain.KnowledgeEntry {
	result := make([]domain.KnowledgeEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Status != domain.KnowledgeVerified {
			continue
		}
		if entry.BranchScope != "" || entry.ProductLineID != "" {
			continue
		}
		result = append(result, entry)
	}
	return result
}
