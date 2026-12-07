package selfupdate

import (
	"slices"
	"testing"
)

func TestLinuxWorkerUsesSeparateSystemdUnit(t *testing.T) {
	want := []string{"--user", "--collect", "--unit=aha2-self-update-job", "--property=Type=exec",
		"--property=RuntimeMaxSec=22min", "--", "/existing dir/aha2", "self-update-worker", "/plan dir/install.json"}
	if got := systemdWorkerArgs("job", "/existing dir/aha2", "/plan dir/install.json"); !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
