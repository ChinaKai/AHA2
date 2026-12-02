package browser

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The running host owns the login fence. An AHA restart, a stale dialog, and a
// second client must all observe the same exclusive owner and deadline.
func activeLogin(fence string, now time.Time) (string, bool) {
	id, raw, found := strings.Cut(fence, "@")
	if !found || !strings.HasPrefix(id, "browser_login_") {
		return "", false
	}
	deadline, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && now.UnixMilli() < deadline
}

func loginInUse() error {
	return conflict("browser_login_in_use", "Owner 正在登录该 Profile，请结束登录后再共享")
}

// StartLogin keeps the native window workflow for headed sessions. Only a
// headless login gets a web handle; it never creates a Task grant.
func (s *Service) StartLogin(ctx context.Context, actor, profile string) (SessionView, bool, error) {
	view, reused, err := s.StartSession(ctx, actor, profile)
	if err != nil {
		return view, reused, err
	}
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	session, err := s.host.Session(ctx, profile)
	if err != nil {
		return view, reused, sanitizeHostError(err)
	}
	if session.ID != view.HostSessionID {
		return view, reused, conflict("browser_session_changed", "会话已切换，请重试")
	}
	view.DisplayMode = session.DisplayMode
	if session.DisplayMode != "headless" {
		return view, reused, nil
	}
	now := s.now()
	grants, err := s.store.BrowserTaskGrantsForProfileActive(ctx, profile, now)
	if err != nil {
		return view, reused, err
	}
	if len(grants) != 0 {
		return view, reused, conflict("browser_profile_in_use", "请先结束 Task 共享，再打开独占登录")
	}
	id := domain.NewID("browser_login")
	fence := id + "@" + strconv.FormatInt(now.Add(5*time.Minute).UnixMilli(), 10)
	if err = s.host.SetFence(ctx, profile, session.ID, session.Fence, fence); err != nil {
		return view, reused, s.fenceError(ctx, err)
	}
	view.LoginID = id
	s.audit(ctx, actor, "browser_login.start", "browser_profile", profile, nil)
	return view, reused, nil
}

func (s *Service) loginSession(ctx context.Context, profile, login string) (HostSession, error) {
	if s.host == nil {
		return HostSession{}, newError(http.StatusServiceUnavailable, "browser_host_unavailable", "浏览器宿主不可用")
	}
	session, err := s.host.Session(ctx, profile)
	if err != nil {
		return HostSession{}, sanitizeHostError(err)
	}
	id, active := activeLogin(session.Fence, s.now())
	if !active || id != login || session.DisplayMode != "headless" {
		return HostSession{}, conflict("browser_login_expired", "登录控制已结束，请重新打开")
	}
	return session, nil
}

func (s *Service) EndLogin(ctx context.Context, actor, profile, login string) error {
	session, err := s.loginSession(ctx, profile, login)
	if err != nil {
		return err
	}
	if err := s.host.SetFence(ctx, profile, session.ID, session.Fence, "login_closed"); err != nil {
		return s.fenceError(ctx, err)
	}
	s.audit(ctx, actor, "browser_login.end", "browser_profile", profile, nil)
	return nil
}

func (s *Service) LoginTabs(ctx context.Context, profile, login string) ([]HostTab, error) {
	session, err := s.loginSession(ctx, profile, login)
	if err != nil {
		return nil, err
	}
	tabs, err := s.host.ListTabs(ctx, profile, session.ID)
	if err != nil {
		return nil, sanitizeHostError(err)
	}
	if _, err := s.loginSession(ctx, profile, login); err != nil {
		return nil, err
	}
	return tabs, nil
}

func (s *Service) OpenLoginTab(ctx context.Context, profile, login, raw string) (HostTab, error) {
	target, err := validateTargetURL(raw)
	if err != nil {
		return HostTab{}, err
	}
	session, err := s.loginSession(ctx, profile, login)
	if err != nil {
		return HostTab{}, err
	}
	tab, err := s.host.OpenTab(ctx, profile, session.ID, target, session.Fence)
	return tab, sanitizeHostError(err)
}

func (s *Service) LoginFrame(ctx context.Context, profile, login, tab string) (HostFrame, error) {
	session, err := s.loginSession(ctx, profile, login)
	if err != nil {
		return HostFrame{}, err
	}
	frame, err := s.host.Frame(ctx, profile, session.ID, tab)
	if err != nil {
		return HostFrame{}, sanitizeHostError(err)
	}
	if _, err := s.loginSession(ctx, profile, login); err != nil {
		return HostFrame{}, err
	}
	return frame, nil
}

func (s *Service) LoginAction(ctx context.Context, actor, profile, login, tab string, action HostAction) error {
	action, err := normalizeAction(action, true)
	if err != nil {
		return err
	}
	session, err := s.loginSession(ctx, profile, login)
	if err != nil {
		return err
	}
	_, err = s.host.Action(ctx, profile, session.ID, tab, action, session.Fence)
	s.auditActionResult(ctx, actor, "browser_login.action", map[string]any{"profile_id": profile, "kind": action.Kind, "source": "owner"}, err)
	return sanitizeHostError(err)
}
