package channel

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Managed group hosts start as empty directories. Give agy's read-only Git
// fingerprint a HEAD without staging or committing any host workspace files.
func (s *Service) prepareAgyChannelHost(ctx context.Context, workspaceID string) error {
	item, err := s.store.Workspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("读取渠道宿主 Workspace 失败：%w", err)
	}
	if item.ReadOnly {
		return fmt.Errorf("agy 渠道群聊需要可写的宿主 Workspace")
	}
	if item.SSHCredentialRef != "" && s.secrets != nil {
		item.SSHPassword, _ = s.secrets.Get(item.SSHCredentialRef)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s.createMu.Lock()
	defer s.createMu.Unlock()
	runner := workspace.RunnerFor(item)
	gitDir := workspace.JoinRemotePath(item, item.RootPath, ".git")
	run := func(args ...string) (string, error) {
		prefix := append([]string{"--git-dir=" + gitDir, "--work-tree=" + item.RootPath}, workspace.GitSafetyArgs(workspace.IsWindowsWorkspace(item))...)
		result, err := runner.Run(ctx, workspace.Command{
			Executable: "git", Args: append(prefix, args...), Dir: item.RootPath,
			Env: map[string]string{"GIT_OPTIONAL_LOCKS": "0"},
		}, nil)
		if err != nil {
			return "", fmt.Errorf("准备 agy 渠道群聊的 Git 基线失败（git %s）：%w", args[0], err)
		}
		if result.ExitCode != 0 {
			return "", fmt.Errorf("准备 agy 渠道群聊的 Git 基线失败（git %s，退出码 %d）", args[0], result.ExitCode)
		}
		return strings.TrimSpace(result.Stdout), nil
	}
	// Explicit git-dir keeps Git from initializing or using a parent checkout.
	if _, err := run("rev-parse", "--resolve-git-dir", gitDir); err != nil {
		if _, err := run("init", "--quiet", "--template="); err != nil {
			return err
		}
	}
	if _, err := run("rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		return nil
	}
	tree, err := run("mktree")
	if err != nil {
		return err
	}
	commit, err := run("-c", "user.name=AHA2", "-c", "user.email=aha2@localhost", "-c", "commit.gpgSign=false",
		"commit-tree", tree, "-m", "Initialize channel workspace")
	if err != nil {
		return err
	}
	if _, err := run("update-ref", "HEAD", commit, ""); err != nil {
		// Another process may have initialized the same directory.
		if _, checkErr := run("rev-parse", "--verify", "HEAD^{commit}"); checkErr != nil {
			return err
		}
	}
	return nil
}
