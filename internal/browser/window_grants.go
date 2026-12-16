package browser

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// WindowRequest binds one owner-issued grant to one window of the persistent
// host session. No browser target ID or user-supplied scope crosses this API.
type WindowRequest struct {
	SessionID     string `json:"session_id"`
	TaskID        string `json:"task_id"`
	GrantID       string `json:"grant_id"`
	ExpectedFence string `json:"expected_fence"`
	Action        string `json:"action"`
	ExpiresAt     int64  `json:"expires_at"`
}

type windowHost interface {
	TaskWindow(context.Context, string, WindowRequest) error
}

func (h *HTTPHost) TaskWindow(ctx context.Context, profileID string, request WindowRequest) error {
	var result struct {
		OK bool `json:"ok"`
	}
	if err := h.call(ctx, http.MethodPost, profilePath(profileID)+"/windows", request, &result); err != nil {
		return err
	}
	if !result.OK {
		return conflict("browser_window_unsupported", "%s", hostErrorMessage("browser_window_unsupported"))
	}
	return nil
}

func (m *HostManager) TaskWindow(ctx context.Context, profileID string, request WindowRequest) error {
	host, err := m.available()
	if err != nil {
		return err
	}
	return host.TaskWindow(ctx, profileID, request)
}

func (s *Service) windowRequest(ctx context.Context, host HostSession, grant domain.BrowserTaskGrant, action string) error {
	windows, ok := s.host.(windowHost)
	if !ok || host.WindowGrants == nil || host.WindowTasks == nil || host.ID == "" {
		return conflict("browser_window_unsupported", "%s", hostErrorMessage("browser_window_unsupported"))
	}
	request := WindowRequest{SessionID: host.ID, GrantID: grant.ID, TaskID: grant.TaskID, Action: action, ExpectedFence: host.Fence}
	if !grant.ExpiresAt.IsZero() {
		request.ExpiresAt = grant.ExpiresAt.UnixMilli()
	}
	if err := windows.TaskWindow(ctx, grant.ProfileID, request); err != nil {
		return s.fenceError(ctx, err)
	}
	return nil
}

// Called with grantMu held. The host must confirm an isolated window before
// publishing the grant. A failed store write only rolls back that window.
func (s *Service) acquireWindow(ctx context.Context, actor string, host HostSession, grant domain.BrowserTaskGrant, refresh bool) (GrantView, error) {
	if refresh && (!slices.Contains(host.WindowGrants, grant.ID) || host.WindowTasks[grant.ID] != grant.TaskID) {
		return GrantView{}, conflict("browser_window_closed", "任务窗口已关闭，请重新授权")
	}
	if err := s.windowRequest(ctx, host, grant, "open"); err != nil {
		return GrantView{}, err
	}
	if refresh {
		renewed, err := s.store.RefreshBrowserTaskGrantLease(ctx, grant.ID, grant.Capabilities, grant.ExpiresAt, s.now())
		if err != nil {
			return GrantView{}, err
		}
		return s.grantView(ctx, renewed), nil
	}
	created, _, reused, err := s.store.AcquireBrowserTaskGrant(ctx, grant, s.now())
	if err != nil || reused {
		_ = s.windowRequest(context.WithoutCancel(ctx), host, grant, "release")
		if err != nil {
			return GrantView{}, s.acquireError(ctx, err)
		}
	}
	s.audit(ctx, actor, "browser_grant.create", "browser_task_grant", created.ID, map[string]any{
		"profile_id": created.ProfileID, "task_id": created.TaskID, "session_id": created.SessionID,
		"shared_window": true, "capabilities": created.Capabilities, "expires_at": created.ExpiresAt,
	})
	return s.grantView(ctx, created), nil
}

func (s *Service) revokeWindow(ctx context.Context, actor string, grant domain.BrowserTaskGrant, reason string) (GrantView, error) {
	if err := s.store.RevokeBrowserTaskGrant(ctx, grant.ID, s.now()); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return GrantView{}, err
	}
	if err := s.store.DeleteBrowserTabsForGrant(ctx, grant.ID); err != nil {
		return GrantView{}, err
	}
	s.audit(ctx, actor, "browser_grant.release", "browser_task_grant", grant.ID, map[string]any{
		"profile_id": grant.ProfileID, "task_id": grant.TaskID, "shared_window": true, "reason": reason,
	})
	return s.Grant(ctx, grant.ID)
}

func (s *Service) releaseWindow(ctx context.Context, actor string, grant domain.BrowserTaskGrant) (GrantView, error) {
	session, err := s.store.BrowserSession(ctx, grant.SessionID)
	if err != nil {
		return GrantView{}, err
	}
	if session.Active() {
		if s.host == nil {
			return GrantView{}, conflict("browser_host_unavailable", "%s", hostErrorMessage("browser_host_unavailable"))
		}
		current, err := s.host.Session(ctx, grant.ProfileID)
		if err != nil && Code(err) != "browser_session_not_found" {
			return GrantView{}, sanitizeHostError(err)
		}
		if err == nil && current.ID == session.HostSessionID {
			if err := s.windowRequest(ctx, current, grant, "release"); err != nil {
				return GrantView{}, err
			}
		}
	}
	return s.revokeWindow(ctx, actor, grant, "released")
}

func ended(task domain.Task) bool {
	return task.Status == domain.TaskCompleted || task.Status == domain.TaskCancelled
}

// Refresh against a fresh host snapshot under grantMu so an earlier poll
// cannot revoke a sibling whose window was created while that poll ran.
func (s *Service) reconcileWindows(ctx context.Context, session domain.BrowserSession) error {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	current, err := s.host.Session(ctx, session.ProfileID)
	if err != nil {
		return sanitizeHostError(err)
	}
	if current.ID != session.HostSessionID {
		return conflict("browser_session_changed", "浏览器会话已切换")
	}
	grants, err := s.store.BrowserGrantsForSession(ctx, session.ID)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, g := range grants {
		if !g.SharedWindow {
			continue
		}
		task, err := s.store.Task(ctx, g.TaskID)
		if err != nil {
			return err
		}
		if g.Active(s.now()) && !ended(task) && slices.Contains(current.WindowGrants, g.ID) && current.WindowTasks[g.ID] == g.TaskID {
			live[g.ID] = true
			continue
		}
		if current.WindowTasks[g.ID] == g.TaskID {
			if err := s.windowRequest(ctx, current, g, "release"); err != nil {
				return err
			}
			delete(current.WindowTasks, g.ID)
		}
		if _, err := s.revokeWindow(ctx, "system", g, "window_closed_or_task_ended"); err != nil {
			return err
		}
	}
	// Includes grants deleted through a cascading task delete, and a host
	// allocation interrupted before the grant transaction committed.
	for id, task := range current.WindowTasks {
		if !live[id] {
			g := domain.BrowserTaskGrant{ID: id, TaskID: task, ProfileID: session.ProfileID}
			if err := s.windowRequest(ctx, current, g, "release"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Reconcile even if no Task panel is open. Browser loss closes the original
// session and revokes its grants; a new browser never adopts those windows.
func (s *Service) WatchTaskWindows(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sessions, err := s.store.LiveBrowserSessions(ctx)
			if err != nil {
				continue
			}
			for _, session := range sessions {
				if session.HostID != s.hostID || s.host == nil {
					continue
				}
				// A healthy idle or exclusive session needs no write and
				// polling must not change its LastUsedAt.
				host, err := s.host.Session(ctx, session.ProfileID)
				if Code(err) == "browser_session_not_found" || (err == nil && (host.ID != session.HostSessionID || host.State == domain.BrowserSessionStateClosed)) {
					_, _ = s.RefreshSession(ctx, session.ProfileID)
				} else if err == nil && host.Fence == "shared" {
					_ = s.reconcileWindows(ctx, session)
				}
			}
		}
	}
}
