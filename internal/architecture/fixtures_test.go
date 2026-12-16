package architecture_test

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestDependencyFixtures(t *testing.T) {
	const legacy = "internal/app/legacy.go"
	const adapter = module + "/plugins/example"
	const oldImport = "package app\nimport _ \"" + adapter + "\"\n"
	allowed := map[dependency]string{{legacy, adapter}: "旧接口仍在转换类型，迁移后删除"}
	for _, test := range []struct {
		name, file, src, want string
	}{
		{"legal", "internal/domain/id.go", `package domain
			import "net"
			// import "database/sql"
			const note = "net/http"
			var _ = net.ParseIP`, ""},
		{"similar path", "internal/app/more.go", "package app\nimport _ \"" + module + "/pluginsupport\"", ""},
		{"test files", "internal/domain/id_test.go", "package domain\nimport _ \"os\"", ""},
		{"test data", "internal/domain/testdata/bad.go", "package domain\nimport _ \"os\"", ""},
		{"infrastructure", "internal/domain/sub/db.go", "package sub\nimport _ \"database/sql/driver\"", "database/sql/driver"},
		{"internal", "internal/domain/job.go", "package domain\nimport _ \"" + module + "/internal/store\"", module + "/internal/store"},
		{"external", "internal/domain/db.go", "package domain\nimport _ \"modernc.org/sqlite\"", "modernc.org/sqlite"},
		{"tagged", "internal/domain/x_windows.go", "//go:build windows && special\n\npackage domain\nimport web \"net\\x2fhttp\"\nvar _ web.Client", "net/http"},
		{"reverse", "internal/backend/x.go", "package backend\nimport _ `" + module + "/internal/store/sub`", module + "/internal/store/sub"},
		{"other platform", "internal/workspace/x_darwin_arm64.go", "package workspace\nimport _ \"" + module + "/internal/app\"", module + "/internal/app"},
		{"new file", "internal/app/other.go", oldImport, adapter},
		{"different plugin", legacy, oldImport + "import _ \"" + adapter + "/other\"", adapter + "/other"},
		{"stale", legacy, "package app\n", "例外已失效"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := fstest.MapFS{legacy: {Data: []byte(oldImport)}}
			tree[test.file] = &fstest.MapFile{Data: []byte(test.src)}
			got, err := checkDependencies(tree, allowed)
			if err != nil {
				t.Fatal(err)
			}
			if test.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected violations: %v", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], test.file) || !strings.Contains(got[0], test.want) {
				t.Fatalf("want one diagnostic for %s containing %q, got %v", test.file, test.want, got)
			}
		})
	}
}

func TestRetiredDocumentImports(t *testing.T) {
	const cloudread = module + "/plugins/feishu/cloudread"
	for _, name := range []string{"channel_document.go", "channel_document_media.go", "channel_document_write.go"} {
		t.Run(name, func(t *testing.T) {
			file := "internal/app/" + name
			tree := fstest.MapFS{file: {Data: []byte("package app\nimport _ \"" + cloudread + "\"\n")}}
			got, err := checkDependencies(tree, exceptions)
			if err != nil || len(got) != 1 || !strings.Contains(got[0], file) || !strings.Contains(got[0], "imports \""+cloudread+"\"") {
				t.Fatalf("expected forbidden import in %s, got %v, %v", file, got, err)
			}
		})
	}
}
