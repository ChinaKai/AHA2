package hostedapp

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Only the checked home can be removed. A diagnosis must use a read-only
// query, never force removal or operate on a referring container.
func TestPurgeFailureAndRetry(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("local Docker CLI fixture")
	}
	ctx := t.Context()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	m := New(dir, nil)
	defer m.Shutdown()
	i := Instance{strings.Repeat("1", 32), "Notes", "editor"}
	home := volume(i)
	r := record{Instance: i, Owner: "owner", Phase: archived, Prepared: true, Target: Endpoint{Kind: "unix", Engine: digest("test")}}
	if err := m.save(r); err != nil {
		t.Fatal(err)
	}
	cli := `#!/bin/sh
[ "$1" = "--host=unix:///var/run/docker.sock" ] || exit 1
shift
read mode < "$HOME/mode"
case "$1 $2" in
 "info --format") echo 'test linux x86_64';;
 "volume inspect")
   [ "$5" = '` + home + `' ] || exit 1
   if [ "$mode" = foreign ]; then echo 'foreign local 0'; else echo '` + identity(i) + ` local 0'; fi;;
 "volume ls")
   case "$*" in
    *"name=^` + home + `$"*) ;;
    *) exit 1;;
   esac
   case "$*" in
    *"dangling=false"*)
     case "$mode" in
      busy) echo '` + home + `';;
      other) echo 'unrelated';;
      query_failed) exit 1;;
     esac;;
    *) echo '` + home + `';;
   esac;;
 "volume rm")
   if [ "$#" = 3 ] && [ "$3" = '` + home + `' ]; then
     echo "$mode" >> "$HOME/removals"
     if [ "$mode" = success ]; then exit 0; fi
     echo "opaque diagnostic" >&2
     exit 1
   fi
   echo "unexpected args" >> "$HOME/removals"; exit 1;;
 *) echo "unexpected command" >> "$HOME/removals"; exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(cli), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ mode, code string }{
		{"foreign", "app_ownership"}, {"busy", "app_volume_in_use"}, {"other", "app_purge_failed"},
		{"query_failed", "app_purge_failed"}, {"unconfirmed", "app_purge_failed"}, {"success", ""},
	} {
		if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(tc.mode+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := m.Manage(ctx, "owner", i.ID, "purge", ""); err != ErrInvalid {
			t.Fatalf("confirmation: %v", err)
		}
		err := m.Manage(ctx, "owner", i.ID, "purge", i.ID)
		if (tc.code == "") != (err == nil) || err != nil && err.Error() != tc.code {
			t.Errorf("%s: got %v, want %s", tc.mode, err, tc.code)
		}
		list, err := m.List(ctx, "owner")
		if err != nil {
			t.Fatal(err)
		}
		if tc.mode == "success" {
			if len(list) != 0 {
				t.Fatal("purge did not finish")
			}
			continue
		}
		phase := purging
		if tc.mode == "foreign" {
			phase = archived
		}
		if len(list) != 1 || list[0].State != phase {
			t.Fatalf("%s: %#v", tc.mode, list)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "removals"))
	if err != nil || string(data) != "busy\nother\nquery_failed\nunconfirmed\nsuccess\n" {
		t.Fatalf("unexpected engine writes: %q %v", data, err)
	}
}
