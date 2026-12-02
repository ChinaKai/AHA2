package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

type agyPermissionToolCall struct {
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	RawInput  json.RawMessage `json:"rawInput"`
	Args      json.RawMessage `json:"args"`
	Locations []struct {
		Path string `json:"path"`
	} `json:"locations"`
}

func (tool agyPermissionToolCall) writePath() string {
	target := agyWritePath(tool.RawInput)
	if target == "" || (len(tool.Args) != 0 && agyWritePath(tool.Args) != target) {
		return ""
	}
	for _, location := range tool.Locations {
		if location.Path != target {
			return ""
		}
	}
	return target
}

// The observed agy write_file payload has one Path, with optional Content and
// Overwrite values. An unfamiliar shape or duplicate field cannot authorize an
// operation the adapter may interpret differently from the tool.
func agyWritePath(input json.RawMessage) string {
	if !utf8.Valid(input) || !json.Valid(input) {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return ""
	}
	seen := make(map[string]bool, 3)
	var target string
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return ""
		}
		seen[key] = true
		switch key {
		case "Path":
			err = decoder.Decode(&target)
		case "Content":
			var content string
			err = decoder.Decode(&content)
		case "Overwrite":
			var overwrite bool
			err = decoder.Decode(&overwrite)
		default:
			return ""
		}
		if err != nil {
			return ""
		}
	}
	return target
}

type agyWriteScope struct {
	runner  workspace.Runner
	workDir string
	root    string
}

func (turn *agyTurn) allowsNativeWrite(ctx context.Context, tool agyPermissionToolCall) bool {
	return tool.Name == "write_file" && (turn.fullAccess || turn.writeScope.allows(ctx, tool.writePath()))
}

func (scope *agyWriteScope) allows(ctx context.Context, target string) bool {
	if scope == nil || target == "" || strings.TrimSpace(target) != target || strings.HasPrefix(target, "~") {
		return false
	}
	if workspace.IsWindowsRunner(scope.runner) {
		return scope.allowsWindows(ctx, target)
	}
	if strings.Contains(target, "://") || strings.HasSuffix(target, "/") || strings.ContainsAny(target, "\x00\r\n\\\uFFFD") {
		return false
	}
	if !path.IsAbs(target) {
		// Preserve the raw components until traversal has been checked.
		target = scope.workDir + "/" + target
	}
	relative, ok := strings.CutPrefix(target, scope.root+"/")
	if !ok || agyUnsafePathComponent(relative) {
		return false
	}
	relative = path.Clean(relative)
	if relative == "." || path.IsAbs(relative) {
		return false
	}
	result, err := scope.runner.Run(ctx, workspace.Command{
		Executable: "bash", Args: []string{"-c", agyVerifyWritePath, "aha2-agy-write-path", scope.root, relative},
		Dir: scope.root, Timeout: 10 * time.Second, OutputLimit: 1024, KillTree: true,
	}, nil)
	return err == nil && ctx.Err() == nil && result.ExitCode == 0
}

func agyUnsafePathComponent(target string) bool {
	for _, component := range strings.Split(target, "/") {
		if component == ".." || strings.EqualFold(component, ".git") {
			return true
		}
	}
	return false
}

// Check the path on the host running agy, including a separate SSH command
// when needed. Refuse all symlink components and non-regular or shared files.
// The approval applies to this checked path at the time of the request.
const agyVerifyWritePath = `
set -euo pipefail
root=$(pwd -P)
test "$root" = "$1"
IFS=/ read -r -a parts <<< "$2"
current=$root
last=$((${#parts[@]} - 1))
for index in "${!parts[@]}"; do
  current="$current/${parts[index]}"
  test ! -L "$current"
  if [ "$index" -lt "$last" ]; then
    if [ -e "$current" ]; then
      test -d "$current" && test -x "$current" || exit 1
    fi
  elif [ -e "$current" ]; then
    test -f "$current"
    links=$(stat -c %h -- "$current" 2>/dev/null || stat -f %l "$current")
    test "$links" = 1
  fi
done
`
