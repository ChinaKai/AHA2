package workspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrProfileUnsupported = errors.New("native profile selection unsupported")
	ErrProfileRestored    = errors.New("switch failed, original profile verified")
	ErrProfileRecovery    = errors.New("cannot verify original profile")
)

// ProfileSelection persists only the CLI's directory choice. An empty value
// means the original, implicit home. A CLI owns all files in its own profile.
type ProfileSelection interface {
	Read() (string, error)
	Change(from, to string) error
	Close()
}

type ProfileRequest struct {
	Host         string `json:"host"`
	Email        string `json:"email"`
	Scope        string `json:"scope"`
	Action       string `json:"action"`
	Confirmed    bool   `json:"confirmed"`
	Confirmation string `json:"confirmation"`
	ID           string `json:"-"`
	Session      string `json:"-"`
}

type ProfilePreview struct {
	Current      string `json:"current"`
	Confirmation string `json:"confirmation"`
	Mode         string `json:"mode"`
}

// Use only catalog values for Display. CLI output never goes to HTTP.
type ProfileIdentity struct {
	ID, Display, Organization string
	Expired                   bool
}

type HostProfiles struct {
	Selection      ProfileSelection
	Home, Provider string
	// Native=true probes the unmodified process default after checking the
	// persistent selector. Only the preflight of an inactive profile overrides it.
	Probe    func(ctx context.Context, dir string, native bool) (ProfileIdentity, error)
	Login    func(ctx context.Context, dir string) error
	Validate func(context.Context) error
}

type profilePlan struct {
	host, session, id, email, scope, from, to, mode string
	current, target                                 ProfileIdentity
}
type profileConfirmation struct {
	plan  profilePlan
	key   string
	until time.Time
}

func (p HostProfiles) root() string { return filepath.Join(p.Home, ".aha2-"+p.Provider+"-profiles") }

// Preserve the historical import path unless AHA selected a private profile.
func (p HostProfiles) ImportDir(selected string) (string, error) {
	if selected == "" || filepath.Dir(selected) != p.root() {
		return p.dir(""), nil
	}
	if !plainDirectory(p.root(), false) || !plainDirectory(selected, false) {
		return "", ErrProfileUnsupported
	}
	return selected, nil
}

func (p HostProfiles) dir(path string) string {
	if path == "" {
		return filepath.Join(p.Home, "."+p.Provider)
	}
	return path
}

func profilePrefix(id string) string { return fmt.Sprintf("%x-", sha256.Sum256([]byte(id))) }

func plainDirectory(path string, optional bool) bool {
	info, err := os.Lstat(path)
	return optional && os.IsNotExist(err) || err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func (p HostProfiles) current(ctx context.Context) (string, ProfileIdentity, error) {
	path, err := p.Selection.Read()
	if err != nil {
		return "", ProfileIdentity{}, err
	}
	if path != "" && (filepath.Dir(path) != p.root() || !plainDirectory(p.root(), false)) {
		return "", ProfileIdentity{}, ErrProfileUnsupported
	}
	if !plainDirectory(p.dir(path), path == "") {
		return "", ProfileIdentity{}, ErrProfileUnsupported
	}
	identity, err := p.Probe(ctx, p.dir(path), true)
	return path, identity, err
}

func (p HostProfiles) plan(ctx context.Context, r ProfileRequest) (profilePlan, error) {
	plan := profilePlan{host: r.Host, session: r.Session, id: r.ID, email: r.Email, scope: r.Scope, mode: "enroll"}
	var err error
	if err = p.Validate(ctx); err != nil {
		return plan, err
	}
	plan.from, plan.current, err = p.current(ctx)
	if err != nil {
		return plan, err
	}
	if plan.current.ID == r.ID && !plan.current.Expired {
		return plan, ErrHostLoginTarget
	}
	if !plainDirectory(p.root(), true) {
		return plan, ErrProfileUnsupported
	}
	entries, err := os.ReadDir(p.root())
	if err != nil && !os.IsNotExist(err) {
		return plan, ErrProfileUnsupported
	}
	var candidates []string
	if !plainDirectory(p.dir(""), true) {
		return plan, ErrProfileUnsupported
	}
	if plan.from != "" && plainDirectory(p.dir(""), false) {
		candidates = append(candidates, "")
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), profilePrefix(r.ID)) {
			continue
		}
		path := filepath.Join(p.root(), entry.Name())
		if path == plan.from {
			continue
		}
		if !plainDirectory(path, false) {
			return plan, ErrProfileUnsupported
		}
		candidates = append(candidates, path)
	}
	for _, path := range candidates {
		identity, err := p.Probe(ctx, p.dir(path), false)
		if err != nil {
			return plan, err
		}
		if identity.ID == "" || identity.Expired {
			continue
		}
		if identity.ID != r.ID {
			if path == "" {
				continue
			}
			return plan, ErrHostLoginMismatch
		}
		if plan.mode == "switch" {
			return plan, ErrHostLoginUnknown
		}
		plan.mode, plan.to, plan.target = "switch", path, identity
	}
	return plan, ctx.Err()
}

func (p HostProfiles) matches(ctx context.Context, path string, want ProfileIdentity) bool {
	actual, id, err := p.current(ctx)
	after, readErr := p.Selection.Read()
	return err == nil && readErr == nil && actual == path && after == path && id == want && ctx.Err() == nil
}

// The caller holds BeginHostLogin and the target account lock. Each preview
// supersedes its predecessor. Rebuild the whole plan before consuming consent.
func (g *HostLoginGate) SelectProfile(ctx context.Context, p HostProfiles, r ProfileRequest) (ProfilePreview, error) {
	var empty ProfilePreview
	previous := g.preview
	g.preview = profileConfirmation{}
	if r.Action != "preview" && (previous.key == "" || previous.key != r.Confirmation || previous.plan.mode != r.Action || !r.Confirmed || !time.Now().Before(previous.until)) {
		return empty, ErrHostLoginTarget
	}
	plan, err := p.plan(ctx, r)
	if err != nil {
		return empty, err
	}
	if r.Action == "preview" {
		key := rand.Text()
		g.preview = profileConfirmation{plan, key, time.Now().Add(90 * time.Second)}
		return ProfilePreview{Current: plan.current.Display, Confirmation: key, Mode: plan.mode}, nil
	}
	if plan != previous.plan || !time.Now().Before(previous.until) {
		return empty, ErrHostLoginTarget
	}
	if plan.mode == "enroll" {
		// Never authorize over an existing login, even an expired one.
		if err := EnsurePrivateClaudeDir(ctx, LocalRunner{}, p.root()); err != nil {
			return empty, ErrProfileUnsupported
		}
		path, err := os.MkdirTemp(p.root(), profilePrefix(r.ID))
		if err != nil {
			return empty, ErrProfileUnsupported
		}
		plan.to = path
		// Refuse a CLI that ignores the new profile and still sees another account.
		fresh, err := p.Probe(ctx, path, false)
		if err == nil && fresh.ID != "" {
			err = ErrProfileUnsupported
		}
		if err == nil {
			err = p.Login(ctx, path)
		}
		if err == nil {
			plan.target, err = p.Probe(ctx, path, false)
			if err == nil && (plan.target.ID != r.ID || plan.target.Expired) {
				err = ErrHostLoginMismatch
			}
		}
		if err != nil {
			cleanupErr := os.RemoveAll(path)
			if !p.original(ctx, plan) || cleanupErr != nil {
				return empty, ErrProfileRecovery
			}
			return empty, err
		}
	}
	if !p.matches(ctx, plan.from, plan.current) {
		if !p.original(ctx, plan) {
			return empty, ErrProfileRecovery
		}
		return empty, ErrHostLoginTarget
	}
	if p.Validate(ctx) != nil || ctx.Err() != nil || (plan.mode == "switch" && !time.Now().Before(previous.until)) {
		return empty, ErrHostLoginTarget
	}
	err = p.Selection.Change(plan.from, plan.to)
	if err == nil && p.matches(ctx, plan.to, plan.target) && p.Validate(ctx) == nil && ctx.Err() == nil {
		return empty, nil
	}
	// Never overwrite an intervening third-party selection.
	if path, readErr := p.Selection.Read(); readErr == nil && path == plan.to {
		_ = p.Selection.Change(plan.to, plan.from)
	}
	if p.original(ctx, plan) {
		return empty, ErrProfileRestored
	}
	return empty, ErrProfileRecovery
}

func (p HostProfiles) original(ctx context.Context, plan profilePlan) bool {
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	return p.matches(recovery, plan.from, plan.current)
}
