package backend

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestAgyNativeWritePermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this write-check fixture uses Unix paths and symlinks")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("agy write checks require bash")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, outside := filepath.Join(base, "workspace"), filepath.Join(base, "workspace-sibling")
	for _, dir := range []string{root, outside, filepath.Join(root, "subdir")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	outsideFile := filepath.Join(outside, "sentinel")
	traversalFile := "traversal-target"
	for _, file := range []string{outsideFile, filepath.Join(outside, traversalFile), filepath.Join(root, "regular")} {
		if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, destination := range map[string]string{
		"escape-dir": outside, "escape-file": outsideFile,
		"dangling": filepath.Join(outside, "absent"), "internal-link": filepath.Join(root, "regular"),
	} {
		if err := os.Symlink(destination, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(outsideFile, filepath.Join(root, "shared-inode")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	runner := workspace.LocalRunner{}
	writeRoot, err := checkAgyWorkspace(context.Background(), Request{Runner: runner, WorkDir: root}, "root")
	if err != nil {
		t.Fatal(err)
	}
	scope := &agyWriteScope{runner: runner, workDir: root, root: writeRoot}
	write := func(target string) json.RawMessage {
		data, err := json.Marshal(map[string]any{"Path": target, "Content": "fixture", "Overwrite": false})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, tc := range []struct {
		name            string
		rawInput        json.RawMessage
		args            json.RawMessage
		location        string
		readOnly        bool
		fullAccess      bool
		workDir         string
		toolName        string
		sessionID       string
		ambiguousOption bool
		allow           bool
	}{
		{name: "absolute new file", rawInput: write(filepath.Join(root, "new")), allow: true},
		{name: "relative new directory", rawInput: write("new dir/file"), allow: true},
		{name: "existing regular file", rawInput: write("regular"), args: write("regular"), location: "regular", allow: true},
		{name: "URI", rawInput: write("file:///outside")},
		{name: "ambiguous allow option", rawInput: write("new"), ambiguousOption: true},
		{name: "absolute sibling", rawInput: write(outsideFile)},
		// Use a separate regular file so the hard-link guard cannot mask a
		// regression in the traversal check.
		{name: "relative traversal", rawInput: write("../workspace-sibling/" + traversalFile)},
		{name: "absolute traversal", rawInput: write(root + "/../workspace-sibling/" + traversalFile)},
		{name: "escaped symlink parent", rawInput: write("escape-dir/file")},
		{name: "escaped symlink target", rawInput: write("escape-file")},
		{name: "dangling symlink", rawInput: write("dangling")},
		{name: "symlink inside workspace", rawInput: write("internal-link")},
		{name: "shared inode", rawInput: write("shared-inode")},
		{name: "workspace root", rawInput: write(root)},
		{name: "non-regular file", rawInput: write("subdir")},
		{name: "git metadata", rawInput: write(".git/config")},
		{name: "git pointer", rawInput: write(".git")},
		{name: "case variant of git metadata", rawInput: write(".GIT/config")},
		{name: "relative from nested cwd", workDir: filepath.Join(root, "subdir"), rawInput: write("new"), allow: true},
		{name: "relative from sibling cwd", workDir: outside, rawInput: write("new")},
		{name: "absolute inside workspace from sibling cwd", workDir: outside, rawInput: write(filepath.Join(root, "new")), allow: true},
		{name: "file as parent", rawInput: write("regular/child")},
		{name: "missing path", rawInput: json.RawMessage(`{"Content":"fixture"}`)},
		{name: "path not a string", rawInput: json.RawMessage(`{"Path":12}`)},
		{name: "duplicate path", rawInput: json.RawMessage(`{"Path":"outside","Path":"new"}`)},
		{name: "unknown input field", rawInput: json.RawMessage(`{"Path":"new","OtherPath":"outside"}`)},
		{name: "conflicting arguments", rawInput: write("new"), args: write(outsideFile)},
		{name: "conflicting location", rawInput: write("new"), location: outsideFile},
		{name: "read only", rawInput: write("new"), readOnly: true},
		{name: "read only outside root", rawInput: write(outsideFile), readOnly: true},
		{name: "full access outside root", rawInput: write(filepath.Join(outside, traversalFile)), fullAccess: true, allow: true},
		{name: "full access parent traversal", rawInput: write("../workspace-sibling/" + traversalFile), fullAccess: true, allow: true},
		{name: "full access symlink", rawInput: write("escape-file"), fullAccess: true, allow: true},
		{name: "full access hard link", rawInput: write("shared-inode"), fullAccess: true, allow: true},
		{name: "full access git metadata", rawInput: write(".git/config"), fullAccess: true, allow: true},
		{name: "full access non-regular target", rawInput: write("subdir"), fullAccess: true, allow: true},
		{name: "full access ambiguous approval option", rawInput: write(outsideFile), fullAccess: true, ambiguousOption: true},
		{name: "full access different tool", rawInput: write(outsideFile), fullAccess: true, toolName: "run_command"},
		{name: "full access different session", rawInput: write(outsideFile), fullAccess: true, sessionID: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := agyTurn{
				rpc:       &agyRPC{input: make(chan string, 1), done: make(chan struct{})},
				sessionID: "fixture", prompting: true,
				fullAccess: tc.fullAccess,
			}
			if !tc.readOnly && !tc.fullAccess {
				scoped := *scope
				if tc.workDir != "" {
					scoped.workDir = tc.workDir
				}
				turn.writeScope = &scoped
			}
			toolName := tc.toolName
			if toolName == "" {
				toolName = "write_file"
			}
			tool := map[string]any{"name": toolName, "kind": "edit", "rawInput": tc.rawInput}
			if tc.args != nil {
				tool["args"] = tc.args
			}
			if tc.location != "" {
				tool["locations"] = []map[string]string{{"path": tc.location}}
			}
			options := []map[string]string{
				{"optionId": "grant-once", "kind": "allow_once"},
				{"optionId": "deny-once", "kind": "reject_once"},
			}
			if tc.ambiguousOption {
				options = append(options, map[string]string{"optionId": "grant-once", "kind": "allow_always"})
			}
			sessionID := tc.sessionID
			if sessionID == "" {
				sessionID = "fixture"
			}
			params, err := json.Marshal(map[string]any{
				"sessionId": sessionID, "toolCall": tool, "options": options,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := turn.handlePermission(context.Background(), agyWireMessage{ID: json.RawMessage("1"), Params: params}); err != nil {
				t.Fatal(err)
			}
			var response struct {
				Result struct {
					Outcome struct {
						OptionID string `json:"optionId"`
					} `json:"outcome"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(<-turn.rpc.input), &response); err != nil {
				t.Fatal(err)
			}
			want := "deny-once"
			if tc.allow {
				want = "grant-once"
			}
			if response.Result.Outcome.OptionID != want {
				t.Errorf("permission = %q, want %q", response.Result.Outcome.OptionID, want)
			}
		})
	}
}
