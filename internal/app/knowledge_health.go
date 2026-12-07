package app

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	"github.com/ChinaKai/AHA2/internal/store"
)

const knowledgePendingLimit = 50

// KnowledgeSpaceHealth is one knowledge space: the global library or a
// project's space.
type KnowledgeSpaceHealth struct {
	Scope     string `json:"scope"`
	ProjectID string `json:"project_id,omitempty"`
	Name      string `json:"name"`
	Source    string `json:"source"`
	Entries   int    `json:"entries"`
	// Pending counts entries marked stale or wrong: they wait for a revision.
	Pending int `json:"pending"`
	// Helped is the total recorded for the entries in this space.
	Helped      int    `json:"helped"`
	HelpedKnown bool   `json:"helped_known"`
	Error       string `json:"error,omitempty"`
}

// KnowledgePending is one entry waiting for a revision.
type KnowledgePending struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Scope       string `json:"scope"`
	ProjectID   string `json:"project_id,omitempty"`
	Space       string `json:"space"`
	Status      string `json:"status"`
	HelpedCount int    `json:"helped_count"`
	Source      string `json:"source"`
}

// KnowledgeHealth summarizes the libraries and their revision queue.
type KnowledgeHealth struct {
	Entries int `json:"entries"`
	Pending int `json:"pending"`
	Helped  int `json:"helped"`
	// HelpedPartial reports that a space could not be read.
	HelpedPartial bool                   `json:"helped_partial"`
	Spaces        []KnowledgeSpaceHealth `json:"spaces"`
	PendingItems  []KnowledgePending     `json:"pending_items"`
	Inbox         int                    `json:"inbox"`
	// Failed counts spaces whose read failed; they are listed with Error and
	// left out of the totals.
	Failed int `json:"failed"`
	// Projects is how many project spaces were read.
	Projects  int   `json:"projects"`
	ElapsedMS int64 `json:"elapsed_ms"`
}

// knowledgeHealthCounts is what one space contributes.
type knowledgeHealthCounts struct {
	entries, pending, helped int
	pendingItems             []KnowledgePending
}

// KnowledgeHealth reads the global library and every project that has a
// knowledge space (system-managed projects have none and are skipped).
// Each space is read from its authoritative source, using the same read
// decision as every other knowledge read.
func (s *Service) KnowledgeHealth(ctx context.Context) (KnowledgeHealth, error) {
	started := time.Now()
	health := KnowledgeHealth{Spaces: []KnowledgeSpaceHealth{}, PendingItems: []KnowledgePending{}}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return KnowledgeHealth{}, err
	}
	spaces := []KnowledgeSpaceHealth{{Scope: "global", Name: "global"}}
	readable := 0
	for _, project := range projects {
		if domain.IsSystemManagedProject(project) || project.KnowledgePolicy == "disabled" || project.KnowledgePolicy == "none" {
			continue
		}
		readable++
		spaces = append(spaces, KnowledgeSpaceHealth{Scope: "project", ProjectID: project.ID, Name: project.Name})
	}
	health.Projects = readable
	pending := []KnowledgePending{}
	var helped map[string]int
	vaultEntries := make(map[string][]knowledgevault.IndexEntry)
	if s.knowledgeVault != nil && s.knowledgeVault.Enabled() {
		helped, err = s.store.VaultHelpedCounts(ctx)
		if err != nil {
			return KnowledgeHealth{}, err
		}
		err = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
			entries, inbox, err := reader.HealthEntries(ctx)
			health.Inbox = inbox
			for _, entry := range entries {
				if entry.Scope == "global" || entry.Scope == "project" {
					vaultEntries[entry.ProjectID] = append(vaultEntries[entry.ProjectID], entry)
				}
			}
			return err
		})
		if err != nil {
			return KnowledgeHealth{}, err
		}
	}
	for _, space := range spaces {
		if err := ctx.Err(); err != nil {
			return KnowledgeHealth{}, err
		}
		counts, source, readErr := s.knowledgeSpaceCounts(ctx, space, vaultEntries[space.ProjectID], helped)
		space.Source = source
		if readErr != nil {
			space.Error = "knowledge_read_failed"
			health.Failed++
			health.HelpedPartial = true
			health.Spaces = append(health.Spaces, space)
			continue
		}
		space.Entries, space.Pending, space.Helped, space.HelpedKnown = counts.entries, counts.pending, counts.helped, true
		health.Entries += counts.entries
		health.Pending += counts.pending
		health.Helped += counts.helped
		health.Spaces = append(health.Spaces, space)
		for i := range counts.pendingItems {
			counts.pendingItems[i].Source = source
		}
		pending = append(pending, counts.pendingItems...)
	}
	// Global first, then projects in the order above; inside a space by title,
	// so the list is stable between reads.
	if len(pending) > knowledgePendingLimit {
		pending = pending[:knowledgePendingLimit]
	}
	if err := ctx.Err(); err != nil {
		return KnowledgeHealth{}, err
	}
	health.PendingItems = pending
	health.ElapsedMS = time.Since(started).Milliseconds()
	return health, nil
}

func (s *Service) knowledgeSpaceCounts(ctx context.Context, space KnowledgeSpaceHealth, entriesInVault []knowledgevault.IndexEntry, helped map[string]int) (knowledgeHealthCounts, string, error) {
	decision := s.knowledgeReadDecision(space.Scope, space.ProjectID)
	if decision.Err != nil {
		return knowledgeHealthCounts{}, "vault", decision.Err
	}
	if decision.Vault {
		return countVaultKnowledgeHealth(space, entriesInVault, helped), "vault", nil
	}
	var entries []domain.KnowledgeEntry
	var err error
	if space.Scope == "global" {
		entries, err = s.store.ListKnowledge(ctx, "global", "", nil)
	} else {
		entries, err = s.store.ListProjectKnowledge(ctx, space.ProjectID, nil)
	}
	if err != nil {
		return knowledgeHealthCounts{}, "legacy", err
	}
	counts := knowledgeHealthCounts{}
	for _, entry := range entries {
		// Index entries are the tree's folders, not knowledge; deprecated
		// entries are retired and drafts are not knowledge yet.
		// The managed global categories (general, agent lessons and its two
		// halves) are folders too, created by AHA.
		if entry.IsIndex || store.IsManagedGlobalKnowledgeCategory(entry.ID) ||
			(entry.Status != domain.KnowledgeVerified && entry.Status != domain.KnowledgeStale) {
			continue
		}
		counts.entries++
		counts.helped += entry.HelpedCount
		if entry.Status == domain.KnowledgeStale || entry.FeedbackState == "stale" || entry.FeedbackState == "wrong" {
			counts.pending++
			status := entry.FeedbackState
			if status != "wrong" {
				status = "stale"
			}
			counts.pendingItems = append(counts.pendingItems, knowledgePendingItem(space, entry.ID, entry.Title, status, entry.HelpedCount))
		}
	}
	sortKnowledgePending(counts.pendingItems)
	return counts, "legacy", nil
}

// countVaultKnowledgeHealth includes documents marked wrong in the revision queue.
func countVaultKnowledgeHealth(space KnowledgeSpaceHealth, entries []knowledgevault.IndexEntry, helped map[string]int) knowledgeHealthCounts {
	counts := knowledgeHealthCounts{}
	for _, entry := range entries {
		path := strings.TrimPrefix(strings.ReplaceAll(entry.Path, "\\", "/"), "./")
		if entry.Scope != space.Scope || entry.Archive || entry.IsIndex || knowledgevault.IsGuideID(entry.ID) ||
			path == knowledgevault.GuideRelativePath || path == knowledgevault.LegacyGuideRelativePath ||
			strings.HasPrefix(path, "archive/") || strings.HasPrefix(path, "orphans/") {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(entry.Status))
		if status == "" {
			status = string(domain.KnowledgeVerified)
		}
		if status != string(domain.KnowledgeVerified) && status != "stale" && status != "wrong" {
			continue
		}
		count := helped[entry.ID]
		counts.entries++
		counts.helped += count
		if status == "stale" || status == "wrong" {
			counts.pending++
			counts.pendingItems = append(counts.pendingItems, knowledgePendingItem(space, entry.ID, entry.Title, status, count))
		}
	}
	sortKnowledgePending(counts.pendingItems)
	return counts
}

func knowledgePendingItem(space KnowledgeSpaceHealth, id, title, status string, helped int) KnowledgePending {
	if strings.TrimSpace(title) == "" {
		title = id
	}
	return KnowledgePending{
		ID: id, Title: truncateAssistantText(title, 120), Scope: space.Scope,
		ProjectID: space.ProjectID, Space: space.Name, Status: status, HelpedCount: helped,
	}
}

func sortKnowledgePending(items []KnowledgePending) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Title < items[j].Title })
}
