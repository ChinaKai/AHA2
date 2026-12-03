package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	viewerWorktreeListLimit    = 256 << 10
	viewerWorktreeProbeTimeout = 5 * time.Second
)

type viewerWorktree struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Head        string `json:"head,omitempty"`
	Main        bool   `json:"main"`
	Default     bool   `json:"default"`
	Task        bool   `json:"task"`
	OutsideRoot bool   `json:"outsideRoot,omitempty"`
	TaskSlug    string `json:"taskSlug,omitempty"`
	Unavailable string `json:"unavailable,omitempty"`
	dir         string
}

// Filesystem-side results are internal. They can contain absolute paths on
// either the control-plane host or the workspace host. Outside is parallel to
// Status: a validated worktree outside the workspace root sets it so the
// caller can label the entry without weakening path checks.
type viewerWorktreePaths struct {
	Root    string   `json:"root"`
	Current string   `json:"current"`
	Common  string   `json:"common"`
	Status  []string `json:"status"`
	Outside []bool   `json:"outside,omitempty"`
}

func viewerWorktreeID(dir string) string {
	hash := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(hash[:])
}

func validViewerWorktreeID(id string) bool {
	return len(id) == 64 && validViewerSHA(id)
}

func parseViewerWorktrees(data []byte) []viewerWorktree {
	var items []viewerWorktree
	for index, record := range strings.Split(string(data), "\x00\x00") {
		fields := strings.Split(record, "\x00")
		dir, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok || dir == "" || len(dir) > 4096 || !utf8.ValidString(dir) || slices.Contains(fields[1:], "bare") {
			continue
		}
		item := viewerWorktree{ID: viewerWorktreeID(dir), Name: path.Base(filepath.ToSlash(dir)), Path: filepath.ToSlash(dir), Main: index == 0, dir: dir}
		for _, field := range fields[1:] {
			if head, ok := strings.CutPrefix(field, "HEAD "); ok && validViewerSHA(head) && strings.Trim(head, "0") != "" {
				item.Head = head[:7]
			}
			if branch, ok := strings.CutPrefix(field, "branch refs/heads/"); ok {
				item.Branch = branch
			}
		}
		item.TaskSlug = viewerWorktreeTaskSlug(item.Branch, item.Name)
		items = append(items, item)
	}
	return items
}

// viewerWorktreeTaskSlug picks the task identifier out of a task worktree's
// branch or directory name, for example "task_009_a3f81c".
func viewerWorktreeTaskSlug(values ...string) string {
	for _, value := range values {
		value = strings.TrimPrefix(value, "aha/")
		if !strings.HasPrefix(value, "task_") || len(value) <= len("task_") || len(value) > 80 {
			continue
		}
		valid := true
		for _, char := range value[len("task_"):] {
			if (char < '0' || char > '9') && (char < 'a' || char > 'z') && char != '_' {
				valid = false
				break
			}
		}
		if valid {
			return value
		}
	}
	return ""
}

func selectViewerWorktree(ctx context.Context, source viewerFS, req WorkspaceViewerRequest) ([]viewerWorktree, viewerFS, func(), error) {
	git := viewerGit{source: source}
	listCtx, cancelList := context.WithTimeout(ctx, viewerWorktreeProbeTimeout)
	out, err := git.checked(listCtx, viewerWorktreeListLimit, "worktree", "list", "--porcelain", "-z")
	listFailed := err != nil || out.truncated || listCtx.Err() != nil
	cancelList()
	if listFailed {
		if req.Worktree != "" {
			return nil, nil, nil, ErrViewerGit
		}
		return nil, nil, nil, nil
	}
	items := parseViewerWorktrees(out.data)
	dirs := make([]string, len(items))
	for i, item := range items {
		dirs[i] = item.dir
	}
	pathsCtx, cancelPaths := context.WithTimeout(ctx, viewerWorktreeProbeTimeout)
	defer cancelPaths()
	check, err := source.checkWorktreePaths(pathsCtx, req.workspaceRoot, dirs)
	if err != nil || pathsCtx.Err() != nil || len(check.Status) != len(items) {
		if req.Worktree != "" {
			if errors.Is(err, ErrViewerGit) || errors.Is(err, ErrViewerTransport) {
				return nil, nil, nil, err
			}
			return nil, nil, nil, ErrViewerGit
		}
		return nil, nil, nil, nil
	}
	visible := items[:0]
	outside := check.Outside
	if len(outside) != len(items) {
		outside = nil
	}
	var selected *viewerWorktree
	for i, item := range items {
		status := check.Status[i]
		item.Default = item.dir == check.Current
		item.Task = item.Default && req.taskCheckout
		if outside != nil {
			item.OutsideRoot = outside[i]
		}
		if status == "outside" {
			// Not a worktree of this repository, or the path would escape it.
			continue
		}
		if status != "" && !item.Default {
			item.Unavailable = status
		}
		if item.ID == req.Worktree {
			selected = &item
		}
		visible = append(visible, item)
	}
	if req.Worktree == "" {
		return visible, nil, nil, nil
	}
	if selected == nil {
		return nil, nil, nil, ErrViewerWorktree
	}
	if selected.Unavailable != "" {
		return nil, nil, nil, ErrViewerWorktreeMissing
	}
	if selected.Default {
		return visible, nil, nil, nil
	}
	checkout, closeCheckout, err := source.openWorktree(ctx, check, selected.dir)
	return visible, checkout, closeCheckout, err
}

func (source nativeViewerFS) checkWorktreePaths(ctx context.Context, workspaceRoot string, dirs []string) (viewerWorktreePaths, error) {
	check := viewerWorktreePaths{Current: filepath.ToSlash(source.dir), Status: make([]string, len(dirs)), Outside: make([]bool, len(dirs))}
	check.Root, _ = filepath.EvalSymlinks(workspaceRoot)
	git := viewerGit{source: source}
	out, err := git.checked(ctx, 8192, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || out.truncated {
		return check, ErrViewerGit
	}
	common := filepath.Clean(strings.TrimSuffix(string(out.data), "\n"))
	if canonical, err := filepath.EvalSymlinks(common); err == nil && filepath.IsAbs(common) && canonical == common {
		check.Common = common
	}
	for i, dir := range dirs {
		if ctx.Err() != nil {
			return check, ErrViewerGit
		}
		checkout, status, outside := openNativeViewerWorktree(check, dir)
		if status == "" {
			checkout.root.Close()
			check.Outside[i] = outside
		} else {
			check.Status[i] = status
		}
	}
	return check, nil
}

func (source nativeViewerFS) openWorktree(_ context.Context, check viewerWorktreePaths, dir string) (viewerFS, func(), error) {
	checkout, status, _ := openNativeViewerWorktree(check, dir)
	if status != "" {
		return nil, nil, ErrViewerWorktreeMissing
	}
	return checkout, func() { checkout.root.Close() }, nil
}

// openNativeViewerWorktree validates one registered worktree. Worktrees
// inside the workspace root stay confined to it. A worktree outside the root
// is opened at its own directory, but only after its Git metadata proves it
// belongs to the same repository (the common Git directory matches).
func openNativeViewerWorktree(check viewerWorktreePaths, dir string) (nativeViewerFS, string, bool) {
	dir = filepath.FromSlash(dir)
	if !filepath.IsAbs(dir) || !utf8.ValidString(dir) || strings.ContainsAny(dir, "\x00") || filepath.Clean(dir) != dir {
		return nativeViewerFS{}, "outside", false
	}
	for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
		if part == ".." {
			return nativeViewerFS{}, "outside", false
		}
	}
	rel, err := filepath.Rel(check.Root, dir)
	if err != nil || !filepath.IsAbs(check.Root) || !filepath.IsAbs(dir) {
		return nativeViewerFS{}, "outside", false
	}
	outside := rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
	if !outside && rel != "." && !validViewerRepositoryPath(filepath.ToSlash(rel)) {
		return nativeViewerFS{}, "outside", false
	}
	real, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nativeViewerFS{}, "missing", false
	}
	if err != nil {
		return nativeViewerFS{}, "unreadable", false
	}
	if real != dir {
		return nativeViewerFS{}, "outside", false
	}
	if !outside {
		return openNativeViewerWorktreeInRoot(check, dir, rel)
	}
	return openNativeViewerWorktreeOutside(check, dir)
}

func openNativeViewerWorktreeInRoot(check viewerWorktreePaths, dir, rel string) (nativeViewerFS, string, bool) {
	workspace, err := os.OpenRoot(check.Root)
	if err != nil {
		return nativeViewerFS{}, "unreadable", false
	}
	defer workspace.Close()
	parent := nativeViewerFS{root: workspace, dir: check.Root}
	relative := filepath.ToSlash(rel)
	if relative == "." {
		relative = ""
	}
	info, err := parent.info(relative)
	if err != nil || !info.IsDir() {
		return nativeViewerFS{}, "unreadable", false
	}
	handle, err := workspace.OpenRoot(rel)
	if err != nil {
		return nativeViewerFS{}, "unreadable", false
	}
	checkout := nativeViewerFS{root: handle, dir: dir}
	actual, err := handle.Stat(".")
	onDisk, statErr := os.Stat(dir)
	real, realErr := filepath.EvalSymlinks(dir)
	if err == nil && statErr == nil && realErr == nil && real == dir && os.SameFile(info, actual) && os.SameFile(onDisk, actual) {
		checkout.gitDir = checkout.worktreeGitDir(check.Common)
		if checkout.gitDir != "" {
			return checkout, "", false
		}
	}
	handle.Close()
	return nativeViewerFS{}, "unreadable", false
}

func openNativeViewerWorktreeOutside(check viewerWorktreePaths, dir string) (nativeViewerFS, string, bool) {
	handle, err := os.OpenRoot(dir)
	if err != nil {
		return nativeViewerFS{}, "unreadable", false
	}
	checkout := nativeViewerFS{root: handle, dir: dir}
	actual, err := handle.Stat(".")
	onDisk, statErr := os.Stat(dir)
	real, realErr := filepath.EvalSymlinks(dir)
	if err != nil || statErr != nil || realErr != nil || real != dir || !os.SameFile(onDisk, actual) {
		handle.Close()
		return nativeViewerFS{}, "unreadable", false
	}
	checkout.gitDir = checkout.worktreeGitDir(check.Common)
	if checkout.gitDir == "" {
		handle.Close()
		// An existing directory that is not a worktree of this repository is
		// rejected exactly like a path escape.
		return nativeViewerFS{}, "outside", false
	}
	return checkout, "", true
}

func (source nativeViewerFS) worktreeGitDir(common string) string {
	if common == "" {
		return ""
	}
	marker, err := source.root.Lstat(".git")
	if err != nil {
		return ""
	}
	target := filepath.Join(source.dir, ".git")
	if !marker.IsDir() {
		content, err := source.file(context.Background(), ".git")
		raw, ok := strings.CutPrefix(strings.TrimRight(content.Text, "\r\n"), "gitdir: ")
		if err != nil || !ok {
			return ""
		}
		target = resolveViewerGitPath(source.dir, raw)
		if filepath.Dir(target) != filepath.Join(common, "worktrees") {
			return ""
		}
	}
	canonical, err := filepath.EvalSymlinks(target)
	if err != nil || canonical != target || (marker.IsDir() && target != common) {
		return ""
	}
	dir, err := os.OpenRoot(target)
	if err != nil {
		return ""
	}
	defer dir.Close()
	admin := nativeViewerFS{root: dir}
	if !marker.IsDir() {
		for file, expected := range map[string]string{"commondir": common, "gitdir": filepath.Join(source.dir, ".git")} {
			content, err := admin.file(context.Background(), file)
			if err != nil || resolveViewerGitPath(target, strings.TrimRight(content.Text, "\r\n")) != expected {
				return ""
			}
		}
	}
	head, err := admin.file(context.Background(), "HEAD")
	if err != nil || head.Text == "" {
		return ""
	}
	return target
}

func resolveViewerGitPath(dir, value string) string {
	if value == "" || len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
		return ""
	}
	value = filepath.FromSlash(value)
	if !filepath.IsAbs(value) {
		value = filepath.Join(dir, value)
	}
	return filepath.Clean(value)
}
