package hostedapp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

const (
	deleting = "deleting"
	archived = "archived"
	purging  = "purging"
)

type removable interface {
	RemoveInstance(context.Context, Instance) error
	RemoveHome(context.Context, Instance) error
}

// Never remove by container name or remove images. A retry after a partial
// failure verifies every remaining object, including the dedicated network.
func (d Docker) RemoveInstance(ctx context.Context, i Instance) error {
	id, running, err := d.container(ctx, i)
	if err != nil {
		return err
	}
	if id != "" {
		if err = d.checkVolume(ctx, i); err != nil {
			return err
		}
		if running {
			if _, err = d.output(ctx, nil, "stop", "--time", "8", id); err != nil {
				return err
			}
		}
		if _, err = d.short(ctx, "container", "rm", id); err != nil {
			return err
		}
	}
	if i.Template != "wechat" {
		return nil
	}
	found, err := d.short(ctx, "network", "ls", "--filter", "name=^"+network(i)+"$", "--format", "{{.Name}}")
	if err != nil || found == "" {
		return err
	}
	if found != network(i) {
		return ErrConflict
	}
	info, err := d.short(ctx, "network", "inspect", "--format", `{{.Id}} {{index .Labels "io.aha2.hosted-app"}} {{.Driver}} {{len .Containers}}`, found)
	if err != nil {
		return err
	}
	fields := strings.Fields(info)
	if len(fields) != 4 || !containerID.MatchString(fields[0]) || fields[1] != identity(i) || fields[2] != "bridge" || fields[3] != "0" {
		return ErrConflict
	}
	_, err = d.short(ctx, "network", "rm", fields[0])
	return err
}

func (d Docker) RemoveHome(ctx context.Context, i Instance) error {
	home := volume(i)
	filter := "name=^" + home + "$"
	found, err := d.short(ctx, "volume", "ls", "--filter", filter, "--format", "{{.Name}}")
	if err != nil {
		return ErrPurgeFailed
	}
	if found == "" {
		return nil
	}
	if found != home {
		return ErrConflict
	}
	if err = d.checkVolume(ctx, i); err != nil {
		return err
	}
	if _, err = d.short(ctx, "volume", "rm", home); err == nil {
		return nil
	}

	// A created or stopped container can still hold a reference, including
	// a read-only mount. Diagnose the exact volume without parsing CLI errors,
	// naming its users, forcing removal or retrying the write.
	if ctx.Err() == nil {
		referenced, probeErr := d.short(ctx, "volume", "ls", "--filter", filter, "--filter", "dangling=false", "--format", "{{.Name}}")
		if probeErr == nil && referenced == home {
			return ErrVolumeInUse
		}
	}
	return ErrPurgeFailed
}

func (m *Manager) closeViews(s *slot) { m.closeMatching(s, "") }

// Manage is the owner-only lifecycle entry point. Persist intent before any
// delete. A failed delete remains retryable and cannot be raced by Start.
// Permanent removal requires a separate request against an archived record.
func (m *Manager) Manage(ctx context.Context, owner, id, action, value string) error {
	return m.ManageWithRevocation(ctx, owner, id, action, value, nil)
}

// ManageWithRevocation reports each affected Task as soon as deletion has
// durably revoked access, even if container cleanup subsequently fails.
func (m *Manager) ManageWithRevocation(ctx context.Context, owner, id, action, value string, revoked func(string)) error {
	r, s, err := m.lockRecord(ctx, owner, id, lifecycleChange)
	if err != nil {
		return err
	}
	defer s.unlockInstance()
	switch action {
	case "rename":
		if r.Phase != "" {
			return ErrConflict
		}
		r.Name = strings.TrimSpace(value)
		if !valid(r.Instance) {
			return ErrInvalid
		}
		return m.save(r)
	case "restore":
		if r.Phase != archived {
			return ErrConflict
		}
		if _, err = m.resolve(ctx, r); err != nil {
			return err
		}
		r.Phase = ""
		return m.save(r)
	case "rebuild":
		if r.Phase != "" {
			return ErrConflict
		}
	case "delete":
		if r.Phase != "" && r.Phase != deleting {
			return ErrConflict
		}
	case "purge":
		if (r.Phase != archived && r.Phase != purging) || value != id {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	// A previous purge may already have removed the volume before losing
	// its response. Recheck the engine and every object still present.
	check := r
	if r.Phase == purging {
		check.Prepared = false
	}
	driver, err := m.resolve(ctx, check)
	if err != nil {
		return err
	}
	cleanup, ok := driver.(removable)
	if !ok {
		return ErrDocker
	}
	if action == "purge" {
		r.Phase = purging
		if err = m.save(r); err != nil {
			return err
		}
		if err = cleanup.RemoveHome(ctx, r.Instance); err != nil {
			return err
		}
		m.files.Lock()
		defer m.files.Unlock()
		if os.Remove(filepath.Join(m.dir, id+".json")) != nil {
			return ErrStorage
		}
		return nil
	}
	if action == "delete" {
		r.Grants = nil
		r.Phase = deleting
	}
	if action == "rebuild" {
		r.Unstarted = false
	}
	if err = m.save(r); err != nil {
		return err
	}
	if action == "delete" && revoked != nil {
		for task := range check.Grants {
			revoked(task)
		}
	}
	m.closeViews(s)
	if err = cleanup.RemoveInstance(ctx, r.Instance); err != nil {
		return err
	}
	if action == "delete" {
		r.Phase = archived
		return m.save(r)
	}
	return m.prepareStart(ctx, driver, r)
}
