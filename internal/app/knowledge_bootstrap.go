package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	"github.com/ChinaKai/AHA2/internal/store"
)

// InitializeFreshKnowledgeVault bootstraps an empty vault and records its
// fingerprint for the existing sample and import flows.
func InitializeFreshKnowledgeVault(ctx context.Context, manager *knowledgevault.Manager, database *store.Store, fingerprint string) error {
	return initializeFreshKnowledgeVault(ctx, manager, database, fingerprint, func() (knowledgevault.SampleInitResult, error) {
		return manager.Initialize(ctx, false)
	})
}

func initializeFreshKnowledgeVault(ctx context.Context, manager *knowledgevault.Manager, database *store.Store, fingerprint string, initialize func() (knowledgevault.SampleInitResult, error)) error {
	const pending = "pending:"
	config := manager.Config()
	recordSnapshot := func(previous, prefix string) error {
		actual, err := knowledgevault.BootstrapFingerprint(config.VaultPath)
		if err == nil {
			actual = prefix + actual
		}
		return errors.Join(err, database.RecordKnowledgeVaultObserved(ctx, previous, actual))
	}
	if knowledgevault.VaultInitialized(config.VaultPath) {
		if previous, ok := strings.CutPrefix(fingerprint, pending); ok && manager.CanReplaceBootstrap(previous) {
			_, err := manager.Rebuild(ctx)
			prefix := ""
			if err != nil {
				prefix = pending
			}
			return errors.Join(err, recordSnapshot(fingerprint, prefix))
		}
		if fingerprint == "" {
			if err := database.RecordKnowledgeVaultObserved(ctx, "", ""); err != nil {
				return fmt.Errorf("record existing vault: %w", err)
			}
		}
		// A startup interrupted after creating the skeleton can still be
		// missing the derived index. Rebuild it before accepting requests.
		if _, err := os.Stat(config.IndexPath); errors.Is(err, os.ErrNotExist) {
			_, err := manager.Rebuild(ctx)
			return err
		}
		return nil
	}
	if fingerprint != "" {
		return knowledgeSpaceError("knowledge_space_not_ready", "此前初始化的知识库缺少 manifest，请恢复原知识库。", nil)
	}
	if err := requireNoBoundProjectVault(ctx, database); err != nil {
		if IsKnowledgeSpaceNotReadyError(err) {
			return errors.Join(err, database.RecordKnowledgeVaultObserved(ctx, "", ""))
		}
		return err
	}
	if info, err := os.Lstat(config.IndexPath); err == nil && !info.IsDir() {
		return errors.Join(errors.New("knowledge index already exists but the vault manifest is missing; restore the existing vault"),
			database.RecordKnowledgeVaultObserved(ctx, "", ""))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect knowledge index before initialization: %w", err)
	}
	// A failed bootstrap can leave empty directories before the manifest is
	// written. Retry those, and leave manifest-less vaults with files alone.
	if err := filepath.WalkDir(config.VaultPath, func(path string, entry os.DirEntry, err error) error {
		if path == config.VaultPath && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return fmt.Errorf("vault has no manifest and contains %s; automatic initialization requires an empty vault", path)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := initialize(); errors.Is(err, knowledgevault.ErrVaultExists) {
		return nil // A concurrent explicit initialization won.
	} else if err != nil {
		if knowledgevault.VaultInitialized(config.VaultPath) {
			return errors.Join(err, recordSnapshot("", pending))
		}
		return err
	}
	return recordSnapshot("", "")
}

func requireNoBoundProjectVault(ctx context.Context, database *store.Store) error {
	ready, err := database.ProjectsWithKnowledgeState(ctx, domain.KnowledgeStateReady)
	if err != nil {
		return fmt.Errorf("check prior project knowledge spaces: %w", err)
	}
	for _, project := range ready {
		if !domain.IsSystemManagedProject(project) {
			return knowledgeSpaceError("knowledge_space_not_ready", fmt.Sprintf("项目 %s 已有知识空间，请恢复原知识库。", project.ID), nil)
		}
	}
	return nil
}

// prepareProjectVault recovers a missed startup bootstrap on first use.
func (s *Service) prepareProjectVault(ctx context.Context) error {
	err := s.knowledgeVault.CheckProjectSpacePrerequisites()
	manager, ok := s.knowledgeVault.(*knowledgevault.Manager)
	if !errors.Is(err, knowledgevault.ErrVaultNotInitialized) || !ok {
		return err
	}

	s.knowledgeBootstrapMu.Lock()
	defer s.knowledgeBootstrapMu.Unlock()
	if !manager.Enabled() {
		return knowledgevault.ErrDisabled
	}
	err = manager.CheckProjectSpacePrerequisites()
	if !errors.Is(err, knowledgevault.ErrVaultNotInitialized) {
		return err
	}

	if boundErr := requireNoBoundProjectVault(ctx, s.store); boundErr != nil {
		return boundErr
	}
	settings, readErr := s.store.KnowledgeVaultSettings(ctx)
	if readErr != nil {
		return readErr
	}
	legacy, readErr := s.store.LegacyKnowledgeInventory(ctx)
	if readErr != nil {
		return readErr
	}
	cutover, readErr := s.store.LegacyCutoverApplied(ctx)
	if readErr != nil {
		return readErr
	}
	if settings.Configured || settings.VaultPopulated() || settings.BootstrapFingerprint != "" || cutover || legacy.HasLegacy() {
		return err
	}
	if initErr := initializeFreshKnowledgeVault(ctx, manager, s.store, "", func() (knowledgevault.SampleInitResult, error) {
		return manager.InitializeEmptyIfEnabled(ctx)
	}); initErr != nil {
		if knowledgevault.VaultInitialized(manager.Config().VaultPath) || IsKnowledgeSpaceNotReadyError(initErr) {
			return initErr
		}
		return errors.Join(err, initErr)
	}
	return manager.CheckProjectSpacePrerequisites()
}
