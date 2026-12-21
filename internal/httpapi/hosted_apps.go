package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hostedapp"
	"github.com/coder/websocket"
)

func appError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	switch err {
	case hostedapp.ErrInvalid:
		status = http.StatusBadRequest
	case hostedapp.ErrUnknown:
		status = http.StatusNotFound
	case hostedapp.ErrBusy, hostedapp.ErrConflict, hostedapp.ErrStopped, hostedapp.ErrVolumeInUse:
		status = http.StatusConflict
	}
	writeError(w, status, err.Error())
}

func (s *Server) listHostedApps(w http.ResponseWriter, r *http.Request) {
	login, _ := sessionFromContext(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	query := r.URL.Query()
	list, err := s.hostedApps.ListForPage(ctx, login.OwnerID, query.Get("summary") == "1", query["retry"])
	if err != nil && list == nil {
		appError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": list, "location": s.hostedApps.Location(), "partial": err != nil})
}

func (s *Server) hostedEnvironments(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if decodeJSONLimit(r, &req, 64) != nil {
		appError(w, hostedapp.ErrInvalid)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"environments": s.hostedApps.Environments(r.Context())})
}

func (s *Server) createHostedApp(w http.ResponseWriter, r *http.Request) {
	login, _ := sessionFromContext(r.Context())
	var req struct {
		Name        string `json:"name"`
		Environment string `json:"environment"`
		Template    string `json:"template"`
	}
	if decodeJSONLimit(r, &req, 2048) != nil {
		appError(w, hostedapp.ErrInvalid)
		return
	}
	i, err := s.hostedApps.CreateIn(r.Context(), login.OwnerID, req.Name, req.Template, req.Environment)
	if err != nil {
		appError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, i)
}

func (s *Server) changeHostedApp(w http.ResponseWriter, r *http.Request) {
	login, _ := sessionFromContext(r.Context())
	var req struct {
		Value       string `json:"value"`
		Environment string `json:"environment"`
	}
	if decodeJSONLimit(r, &req, 1024) != nil {
		appError(w, hostedapp.ErrInvalid)
		return
	}
	var err error
	switch r.PathValue("action") {
	case "rename", "restore", "rebuild", "delete", "purge":
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
		defer cancel()
		err = s.hostedApps.ManageWithRevocation(ctx, login.OwnerID, r.PathValue("id"), r.PathValue("action"), req.Value, func(taskID string) {
			s.publishTaskSharingEvent(ctx, taskID, "app_grant_changed")
		})
	case "bind":
		err = s.hostedApps.Bind(r.Context(), login.OwnerID, r.PathValue("id"), req.Environment)
	case "start":
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
		defer cancel()
		err = s.hostedApps.Start(ctx, login.OwnerID, r.PathValue("id"))
	case "stop":
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		err = s.hostedApps.Stop(ctx, login.OwnerID, r.PathValue("id"))
	default:
		err = hostedapp.ErrInvalid
	}
	if err != nil {
		appError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appLoginValid(ctx context.Context, login domain.Session) bool {
	current, err := s.store.SessionByTokenHash(ctx, login.TokenHash)
	return err == nil && current.ID == login.ID && current.OwnerID == login.OwnerID &&
		current.ExpiresAt.After(time.Now()) && current.RevokedAt.IsZero() && current.CSRFToken == login.CSRFToken
}

type appInput struct {
	Type    string `json:"type"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Code    int    `json:"code"`
	Down    bool   `json:"down"`
	Desktop bool   `json:"desktop"`
	Text    string `json:"text"`
}

func decodeAppInput(raw []byte) (appInput, bool) {
	var input appInput
	if !strictAppJSON(raw, &input) {
		return input, false
	}
	// Zero coordinates and button-up are meaningful. Reject missing, null
	// and irrelevant fields rather than accepting their Go zero values.
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return input, false
	}
	exact := func(keys ...string) bool {
		if len(fields) != 1+len(keys) || fields["type"] == nil {
			return false
		}
		for _, k := range keys {
			if v := fields[k]; v == nil || string(v) == "null" {
				return false
			}
		}
		return true
	}
	inside := input.X >= 0 && input.X < 1280 && input.Y >= 0 && input.Y < 800
	switch input.Type {
	case "move":
		return input, exact("x", "y") && inside
	case "button":
		return input, exact("x", "y", "down", "code") && inside && input.Code >= 1 && input.Code <= 5
	case "key":
		return input, exact("code", "down") && input.Code >= 9 && input.Code <= 135
	case "text":
		return input, exact("text") && len(input.Text) > 0 && utf8.RuneCountInString(input.Text) <= 64 && strings.IndexFunc(input.Text, unicode.IsControl) < 0
	case "view":
		return input, exact("desktop")
	case "release", "heartbeat":
		return input, exact()
	default:
		return input, false
	}
}

func strictAppJSON(data []byte, out any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(out) == nil && dec.Decode(new(any)) == io.EOF
}

// No session or bearer material in the URL. The handshake binds the current
// cookie's CSRF proof to the requested instance, before opening docker exec.
func (s *Server) hostedAppStream(w http.ResponseWriter, r *http.Request) {
	if !desktopStreamOrigin(r) || r.URL.RawQuery != "" {
		writeError(w, http.StatusForbidden, "origin_rejected")
		return
	}
	login, _ := sessionFromContext(r.Context())
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1024)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	kind, raw, err := ws.Read(ctx)
	cancel()
	var hello struct {
		ID     string              `json:"id"`
		CSRF   string              `json:"csrf"`
		Follow *hostedapp.TaskOpen `json:"follow,omitempty"`
	}
	if err != nil || kind != websocket.MessageText || !strictAppJSON(raw, &hello) || hello.ID != r.PathValue("id") ||
		hello.CSRF == "" || subtle.ConstantTimeCompare([]byte(hello.CSRF), []byte(login.CSRFToken)) != 1 || !s.appLoginValid(r.Context(), login) {
		ws.Close(websocket.StatusPolicyViolation, "authentication_required")
		return
	}
	view, err := s.hostedApps.OpenViewer(r.Context(), login.OwnerID, hello.ID, login.ID, hello.Follow)
	if err != nil {
		ws.Close(websocket.StatusPolicyViolation, err.Error())
		return
	}
	defer view.Close()
	if !s.appLoginValid(view.Context, login) {
		return
	}
	view.Serve(func() { s.pumpAppView(ws, view, login) })
}

func (s *Server) pumpAppView(ws *websocket.Conn, view *hostedapp.View, login domain.Session) {
	ctx, cancel := context.WithCancel(view.Context)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		view.Interrupt()
		ws.CloseNow()
		workers.Wait()
	}()
	// The guest sends a fresh frame at least every four seconds even if idle.
	// A hung exec must not keep the input lease just because the tab is alive.
	frames := make(chan struct{}, 1)
	stalled := time.NewTimer(16 * time.Second)
	defer stalled.Stop()
	// Independent reads keep session expiry and stop effective even during a
	// stalled frame, slow socket, or blocked stdin. Close tears down all pipes.
	workers.Go(func() {
		defer cancel()
		first := true
		for {
			frame, err := hostedapp.ReadFrame(view)
			if err != nil || ctx.Err() != nil {
				return
			}
			if first {
				if !view.FirstOwnerFrame() {
					return
				}
				first = false
			}
			select {
			case frames <- struct{}{}:
			default:
			}
			deadline, done := context.WithTimeout(ctx, 5*time.Second)
			err = ws.Write(deadline, websocket.MessageBinary, frame)
			done()
			if err != nil {
				return
			}
		}
	})
	workers.Go(func() {
		defer cancel()
		enc := json.NewEncoder(view)
		for {
			deadline, done := context.WithTimeout(ctx, 18*time.Second)
			kind, raw, err := ws.Read(deadline)
			done()
			if err != nil || kind != websocket.MessageText {
				return
			}
			event, ok := decodeAppInput(raw)
			if !ok || !s.appLoginValid(ctx, login) || ctx.Err() != nil {
				return
			}
			// A guest that stops reading must not pin this owner indefinitely.
			timeout := time.AfterFunc(4*time.Second, cancel)
			err = enc.Encode(event)
			if !timeout.Stop() || err != nil {
				return
			}
		}
	})
	check := time.NewTicker(time.Second)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-frames:
			stalled.Reset(16 * time.Second)
		case <-stalled.C:
			return
		case <-check.C:
			if !s.appLoginValid(ctx, login) {
				return
			}
		}
	}
}

// Upgraded sockets outlive net/http Server.Shutdown. Drain their local execs
// without stopping any application or discarding its in-memory drafts.
func (s *Server) CloseAppViews() { s.hostedApps.Shutdown() }
