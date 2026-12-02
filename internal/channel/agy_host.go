package channel

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	if item.ReadOnly || item.Locality != "local" || item.Transport != "native" {
		return fmt.Errorf("agy 渠道群聊需要可初始化 Git 基线的本地托管 Workspace")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s.createMu.Lock()
	defer s.createMu.Unlock()
	gitDir := filepath.Join(item.RootPath, ".git")
	run := func(args ...string) (string, error) {
		prefix := append([]string{"--git-dir=" + gitDir, "--work-tree=" + item.RootPath}, workspace.GitSafetyArgs(runtime.GOOS == "windows")...)
		command := exec.CommandContext(ctx, "git", append(prefix, args...)...)
		command.Dir = item.RootPath
		command.Env = []string{"GIT_OPTIONAL_LOCKS=0"}
		for _, pair := range os.Environ() {
			name, _, _ := strings.Cut(pair, "=")
			if !strings.HasPrefix(strings.ToUpper(name), "GIT_") {
				command.Env = append(command.Env, pair)
			}
		}
		output, err := command.Output()
		if err != nil {
			return "", fmt.Errorf("准备 agy 渠道群聊的 Git 基线失败（git %s）：%w", args[0], err)
		}
		return strings.TrimSpace(string(output)), nil
	}
	if _, err := os.Lstat(gitDir); os.IsNotExist(err) {
		if _, err = run("init", "--quiet", "--template="); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("检查渠道宿主 Git 目录失败：%w", err)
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
