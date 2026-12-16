package architecture_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/ChinaKai/AHA2"
const cloudread = module + "/plugins/feishu/cloudread"

type dependency struct {
	file string
	path string
}

// Each exception covers exactly one file and one import. Remove it with that import.
var exceptions = map[dependency]string{
	{"internal/app/channel_document.go", cloudread}:       "读取直接构造飞书 Reader，改由装配层注入读取接口后删除",
	{"internal/app/channel_document_media.go", cloudread}: "媒体选择依赖飞书块 ID 和媒体类型，适配器接管校验和类型转换后删除",
	{"internal/app/channel_document_write.go", cloudread}: "写工具暴露飞书操作和结果类型，换成应用自己的写入契约后删除",
}

func TestDependencyBoundaries(t *testing.T) {
	problems, err := checkDependencies(os.DirFS("../.."), exceptions)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// Match complete path components, including future subpackages.
func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

func violation(d dependency) string {
	if within(d.path, module+"/plugins") {
		return "具体插件应在核心之外装配，通过接口传入"
	}
	if within(d.file, "internal/domain") {
		// Keep pure helpers such as net.ParseIP. Reject outside modules and
		// the explicit I/O boundaries in docs/core-design.md.
		first, _, _ := strings.Cut(d.path, "/")
		if strings.Contains(first, ".") && !within(d.path, module+"/internal/domain") {
			return "领域层只依赖自身和标准库，将外部依赖移到调用方"
		}
		for _, root := range []string{"database/sql", "net/http", "os", "path/filepath", "syscall"} {
			if within(d.path, root) {
				return "领域层不直接访问基础设施，由调用方传入数据"
			}
		}
	}
	if within(d.file, "internal/backend") || within(d.file, "internal/workspace") {
		for _, name := range []string{"app", "execution", "httpapi", "channel", "store"} {
			if within(d.path, module+"/internal/"+name) {
				return "执行底层通过参数或回调接入控制面，持久化由调用方负责"
			}
		}
	}
	return ""
}

func checkDependencies(tree fs.FS, allowed map[dependency]string) ([]string, error) {
	var problems []string
	used := make(map[dependency]bool)
	// Read imports regardless of the host GOOS, GOARCH and build tags.
	err := fs.WalkDir(tree, "internal", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		ignored := strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
		if entry.IsDir() {
			if ignored || name == "testdata" || name == "vendor" {
				return fs.SkipDir
			}
			return nil
		}
		if ignored || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(tree, path)
		if err != nil {
			return err
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			target, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			d := dependency{path, target}
			if fix := violation(d); fix != "" {
				if strings.TrimSpace(allowed[d]) != "" {
					used[d] = true
					continue
				}
				line := set.PositionFor(spec.Path.Pos(), false).Line
				problems = append(problems, fmt.Sprintf("%s:%d imports %q: %s", path, line, target, fix))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for d := range allowed {
		if !used[d] {
			problems = append(problems, fmt.Sprintf("%s → %q: 例外已失效，请删除对应条目", d.file, d.path))
		}
	}
	slices.Sort(problems)
	return problems, nil
}
