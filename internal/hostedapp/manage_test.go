package hostedapp

import (
	"context"
	"testing"
)

type mutableRuntime struct {
	*fakeRuntime
	failRemove, failPurge bool
}

func (f *mutableRuntime) RemoveInstance(ctx context.Context, i Instance) error {
	f.Stop(ctx, i)
	if f.failRemove {
		return ErrCleanup
	}
	return nil
}
func (f *mutableRuntime) RemoveHome(ctx context.Context, i Instance) error {
	delete(f.volumes, i.ID)
	if f.failPurge {
		return ErrCleanup
	}
	return nil
}
func TestManageRecovery(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	driver := &mutableRuntime{fakeRuntime: &fakeRuntime{running: map[string]bool{}, volumes: map[string]bool{}}}
	m := New(dir, driver)
	a, _ := m.Create("owner", "Name", "editor")
	b, _ := m.Create("owner", "Name", "editor")
	for _, id := range []string{a.ID, b.ID} {
		if err := m.Start(ctx, "owner", id); err != nil {
			t.Fatal(err)
		}
	}
	act := func(action, value string, want error) {
		t.Helper()
		if err := m.Manage(ctx, "owner", a.ID, action, value); err != want {
			t.Fatal(action, err)
		}
	}
	if err := m.Manage(ctx, "other", a.ID, "delete", ""); err != ErrUnknown {
		t.Fatal(err)
	}
	act("rename", " ", ErrInvalid)
	act("rename", "Notes", nil)
	v, err := m.Open(ctx, "owner", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	act("rebuild", "", nil)
	if v.Context.Err() == nil || !driver.running[a.ID] || !driver.volumes[a.ID] {
		t.Fatal("rebuild state")
	}
	act("purge", a.ID, ErrInvalid)
	driver.failRemove = true
	act("delete", "", ErrCleanup)
	m.Shutdown()
	m = New(dir, driver)
	defer m.Shutdown()
	if err = m.Start(ctx, "owner", a.ID); err != ErrUnknown {
		t.Fatal(err)
	}
	driver.failRemove = false
	act("delete", "", nil)
	act("purge", b.ID, ErrInvalid)
	act("restore", "", nil)
	if err = m.Start(ctx, "owner", a.ID); err != nil {
		t.Fatal(err)
	}
	act("delete", "", nil)
	driver.failPurge = true
	act("purge", a.ID, ErrCleanup)
	act("restore", "", ErrConflict)
	driver.failPurge = false
	act("purge", a.ID, nil)
	items, err := m.List(ctx, "owner")
	if err != nil || len(items) != 1 || items[0].ID != b.ID || items[0].State != "running" || !driver.volumes[b.ID] || driver.volumes[a.ID] {
		t.Fatal(items, err)
	}
}
