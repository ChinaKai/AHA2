package hostedapp

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestEnvironmentDiscovery(t *testing.T) {
	var b strings.Builder
	for _, c := range utf16.Encode([]rune("\ufeffUbuntu Dev\r\ndocker-desktop\r\n编辑器\n--help\n")) {
		binary.Write(&b, binary.LittleEndian, c)
	}
	all := distros([]byte(b.String()))
	if len(all) != 2 || all[0].Distribution != "Ubuntu Dev" || all[1].Distribution != "编辑器" {
		t.Fatal(all)
	}
	if supports("windows/amd64", "editor") || supports("linux/arm64", "wechat") || !supports("linux/arm64", "editor") {
		t.Fatal("platform")
	}
	m := New(t.TempDir(), nil)
	defer m.Shutdown()
	a, bis := Endpoint{Kind: "desktop", Engine: "a"}, Endpoint{Kind: "wsl", Engine: "a"}
	list := m.remember([]Environment{{ID: "one", target: a}, {ID: "two", target: bis}, {Problem: "unavailable"}})
	if len(list) != 2 || list[0].ID != "one" || len(m.targets) != 1 {
		t.Fatal(list)
	}
}

func TestEnvironmentBindingAndLegacy(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("local CLI fixture")
	}
	dir := t.TempDir()
	cli := func(engine, label string) {
		t.Helper()
		script := "#!/bin/sh\n" + `[ "$1" = --host=unix:///var/run/docker.sock ] || exit 1
[ -z "$DOCKER_HOST$DOCKER_CONTEXT" ] || exit 1
case "$2 $3" in
 "info --format") echo '` + engine + ` linux x86_64';;
 "container ls") exit 0;;
 "volume inspect") echo '` + label + ` local 0';;
 *) exit 1;;
esac
`
		if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("DOCKER_HOST", "invalid")
	t.Setenv("DOCKER_CONTEXT", "remote")
	cli("first", "wrong")
	m := New(dir, nil)
	defer m.Shutdown()
	ctx := t.Context()
	env := m.Environments(ctx)[0]
	if env.ID == "" || env.Platform != "linux/amd64" {
		t.Fatal(env)
	}
	if _, err := m.CreateIn(ctx, "owner", "Notes", "editor", "fake"); err != ErrEnvironment {
		t.Fatal(err)
	}
	app, err := m.CreateIn(ctx, "owner", "Notes", "editor", env.ID)
	if err != nil {
		t.Fatal(err)
	}
	restarted := New(dir, nil)
	defer restarted.Shutdown()
	cli("other", "wrong")
	if err = restarted.Start(ctx, "owner", app.ID); err != ErrEnvironment {
		t.Fatal(err)
	}
	if err = m.Bind(ctx, "owner", app.ID, m.Environments(ctx)[0].ID); err != ErrEnvironment {
		t.Fatal(err)
	}
	r := record{Instance: app, Owner: "owner", Prepared: true}
	if err = m.save(r); err != nil {
		t.Fatal(err)
	}
	if err = m.Start(ctx, "owner", app.ID); err != ErrLegacy {
		t.Fatal(err)
	}
	cli("first", "wrong")
	id := m.Environments(ctx)[0].ID
	if err = m.Bind(ctx, "owner", app.ID, id); err != ErrConflict {
		t.Fatal(err)
	}
	cli("first", identity(app))
	if err = m.Bind(ctx, "owner", app.ID, id); err != nil {
		t.Fatal(err)
	}
	list, err := restarted.List(ctx, "owner")
	if err != nil || len(list) != 1 || list[0].Location != "Linux" || list[0].State != "stopped" {
		t.Fatal(err, list)
	}
}

func TestInventoryDoesNotWakeDistributions(t *testing.T) {
	lookups := 0
	running := func() (map[string]bool, error) { lookups++; return map[string]bool{"live": true}, nil }
	var s Status
	if s.skipSleeping(Endpoint{Kind: "desktop"}, running) || lookups != 0 {
		t.Fatal("Desktop enumerated WSL")
	}
	if s.skipSleeping(Endpoint{Kind: "wsl", Distribution: "Live"}, running) {
		t.Fatal("missed running WSL")
	}
	if !s.skipSleeping(Endpoint{Kind: "wsl", Distribution: "Other"}, running) || s.State != "sleeping" {
		t.Fatal("would wake unrelated WSL")
	}
	if !s.skipSleeping(Endpoint{Kind: "wsl"}, func() (map[string]bool, error) { return nil, ErrWSL }) || s.Problem != "app_wsl" {
		t.Fatal("enumeration failed open")
	}
}
