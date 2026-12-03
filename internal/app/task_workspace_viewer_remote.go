package app

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Remote runners provide process transport. The fixed worker uses directory
// file descriptors and argv-based Git execution. Input travels on stdin.
//
//go:embed task_workspace_viewer_remote.py
var viewerRemoteWorker string

type remoteViewerFS struct {
	root     string
	repo     string
	runner   workspace.Runner
	checkout *viewerRemoteWorktree
}

type viewerRemoteWorktree struct {
	Dir    string `json:"dir"`
	Common string `json:"common"`
}

type viewerRemoteRequest struct {
	Root            string                `json:"root"`
	Repo            string                `json:"repo,omitempty"`
	Op              string                `json:"op"`
	Path            string                `json:"path,omitempty"`
	Args            []string              `json:"args,omitempty"`
	Limit           int                   `json:"limit,omitempty"`
	TimeoutMS       int64                 `json:"timeout_ms,omitempty"`
	ReadLineEndings bool                  `json:"read_line_endings,omitempty"`
	ProbeDirty      bool                  `json:"probe_dirty,omitempty"`
	WorkspaceRoot   string                `json:"workspace_root,omitempty"`
	WorktreePaths   []string              `json:"worktree_paths,omitempty"`
	Checkout        *viewerRemoteWorktree `json:"checkout,omitempty"`
}

type viewerRemoteResponse struct {
	viewerRepositories
	Error         string              `json:"error"`
	Marker        bool                `json:"marker"`
	Tree          viewerTree          `json:"tree"`
	Data          []byte              `json:"data"`
	Exit          int                 `json:"exit"`
	Truncated     bool                `json:"truncated"`
	WorktreePaths viewerWorktreePaths `json:"worktree_paths"`
}

func (source remoteViewerFS) request(ctx context.Context, req viewerRemoteRequest) (viewerRemoteResponse, error) {
	req.Root = source.root
	req.Repo = source.repo
	req.Checkout = source.checkout
	input, err := json.Marshal(req)
	if err != nil {
		return viewerRemoteResponse{}, err
	}
	limit := max(req.Limit, viewerFileLimit)*2 + 4096
	var frame strings.Builder
	result, err := source.runner.Run(ctx, workspace.Command{
		Executable: "python3", Args: []string{"-I", "-c", viewerRemoteWorker},
		Stdin: string(input), OutputLimit: 4096,
	}, func(line string) {
		if frame.Len() <= limit {
			frame.WriteString(line)
		}
	})
	if err != nil || result.ExitCode != 0 || frame.Len() > limit {
		return viewerRemoteResponse{}, ErrViewerTransport
	}
	decoded, err := base64.StdEncoding.DecodeString(frame.String())
	if err != nil {
		return viewerRemoteResponse{}, ErrViewerTransport
	}
	var response viewerRemoteResponse
	if err := json.Unmarshal(decoded, &response); err != nil {
		return viewerRemoteResponse{}, ErrViewerTransport
	}
	switch response.Error {
	case "", "large":
		return response, nil
	case "root":
		return response, ErrViewerUnavailable
	case "missing":
		return response, ErrViewerMissing
	case "path":
		return response, ErrViewerPath
	case "git":
		return response, ErrViewerGit
	case "repo":
		return response, ErrViewerRepoMissing
	case "worktree":
		return response, ErrViewerWorktreeMissing
	default:
		return response, ErrViewerTransport
	}
}

func (source remoteViewerFS) checkWorktreePaths(ctx context.Context, root string, dirs []string) (viewerWorktreePaths, error) {
	result, err := source.request(ctx, viewerRemoteRequest{Op: "worktree_paths", WorkspaceRoot: root, WorktreePaths: dirs})
	return result.WorktreePaths, err
}

func (source remoteViewerFS) openWorktree(_ context.Context, check viewerWorktreePaths, dir string) (viewerFS, func(), error) {
	return remoteViewerFS{
		root: check.Root, runner: source.runner,
		checkout: &viewerRemoteWorktree{Dir: dir, Common: check.Common},
	}, func() {}, nil
}

func (source remoteViewerFS) repositories(ctx context.Context, probeDirty bool) (viewerRepositories, error) {
	result, err := source.request(ctx, viewerRemoteRequest{Op: "repositories", Limit: viewerRepoMetadataLimit, ProbeDirty: probeDirty})
	return result.viewerRepositories, err
}

func (source remoteViewerFS) openRepository(_ context.Context, rel string) (viewerFS, func(), error) {
	if !validViewerRepositoryPath(rel) {
		return nil, nil, ErrViewerRepository
	}
	source.repo = rel
	return source, func() {}, nil
}

func (source remoteViewerFS) available(ctx context.Context) error {
	_, err := source.request(ctx, viewerRemoteRequest{Op: "root"})
	return err
}

func (source remoteViewerFS) gitMarker(ctx context.Context) (bool, error) {
	result, err := source.request(ctx, viewerRemoteRequest{Op: "marker"})
	return result.Marker, err
}

func (source remoteViewerFS) tree(ctx context.Context, rel string) (viewerTree, error) {
	result, err := source.request(ctx, viewerRemoteRequest{Op: "tree", Path: rel, Limit: 4 << 20})
	return result.Tree, err
}

func (source remoteViewerFS) file(ctx context.Context, rel string) (viewerContent, error) {
	result, err := source.request(ctx, viewerRemoteRequest{Op: "file", Path: rel, Limit: viewerFileLimit})
	if result.Error == "large" {
		return viewerContent{Placeholder: "too_large"}, nil
	}
	return viewerText(result.Data), err
}

func (source remoteViewerFS) git(ctx context.Context, limit int, readLineEndings bool, args ...string) (viewerGitOutput, error) {
	req := viewerRemoteRequest{Op: "git", Args: args, Limit: limit, ReadLineEndings: readLineEndings}
	if deadline, ok := ctx.Deadline(); ok {
		req.TimeoutMS = max(1, time.Until(deadline).Milliseconds())
	}
	result, err := source.request(ctx, req)
	return viewerGitOutput{data: result.Data, exit: result.Exit, truncated: result.Truncated}, err
}
