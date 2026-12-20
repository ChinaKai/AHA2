package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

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
	case hostedapp.ErrBusy, hostedapp.ErrConflict, hostedapp.ErrStopped:
		status = http.StatusConflict
	}
	writeError(w, status, err.Error())
}

func (s *Server) listHostedApps(w http.ResponseWriter, r *http.Request) {
	login, _ := sessionFromContext(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	list, err := s.hostedApps.List(ctx, login.OwnerID)
	if err != nil {
		appError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": list, "location": s.hostedApps.Location()})
}

func (s *Server) createHostedApp(w http.ResponseWriter, r *http.Request) {
	login, _ := sessionFromContext(r.Context())
	var req struct {
		Name     string `json:"name"`
		Template string `json:"template"`
	}
	if decodeJSONLimit(r, &req, 2048) != nil {
		appError(w, hostedapp.ErrInvalid)
		return
	}
	i, err := s.hostedApps.Create(login.OwnerID, req.Name, req.Template)
	if err != nil {
		appError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, i)
}

func (s *Server) changeHostedApp(w http.ResponseWriter, r *http.Request) {
	login, _ := sessionFromContext(r.Context())
	var req struct{}
	if decodeJSONLimit(r, &req, 64) != nil {
		appError(w, hostedapp.ErrInvalid)
		return
	}
	var err error
	switch r.PathValue("action") {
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
	inside := input.X >= 0 && input.X < 1280 && input.Y >= 0 && input.Y < 800
	switch input.Type {
	case "move":
		return input, inside
	case "button":
		return input, inside && input.Code >= 1 && input.Code <= 5
	case "key":
		return input, input.Code >= 9 && input.Code <= 135
	case "text":
		return input, len(input.Text) > 0 && len(input.Text) <= 256 && strings.IndexFunc(input.Text, unicode.IsControl) < 0
	case "view", "release", "heartbeat":
		return input, true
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
		ID   string `json:"id"`
		CSRF string `json:"csrf"`
	}
	if err != nil || kind != websocket.MessageText || !strictAppJSON(raw, &hello) || hello.ID != r.PathValue("id") ||
		hello.CSRF == "" || subtle.ConstantTimeCompare([]byte(hello.CSRF), []byte(login.CSRFToken)) != 1 || !s.appLoginValid(r.Context(), login) {
		ws.Close(websocket.StatusPolicyViolation, "authentication_required")
		return
	}
	view, err := s.hostedApps.Open(r.Context(), login.OwnerID, hello.ID)
	if err != nil {
		ws.Close(websocket.StatusPolicyViolation, err.Error())
		return
	}
	defer view.Close()
	if !s.appLoginValid(view.Context, login) {
		return
	}
	s.pumpAppView(ws, view, login)
}

func (s *Server) pumpAppView(ws *websocket.Conn, view *hostedapp.View, login domain.Session) {
	ctx, cancel := context.WithCancel(view.Context)
	defer cancel()
	// Independent reads keep session expiry and stop effective even during a
	// stalled frame, slow socket, or blocked stdin. Close tears down all pipes.
	go func() {
		defer cancel()
		for {
			frame, err := hostedapp.ReadFrame(view)
			if err != nil || ctx.Err() != nil {
				return
			}
			deadline, done := context.WithTimeout(ctx, 5*time.Second)
			err = ws.Write(deadline, websocket.MessageBinary, frame)
			done()
			if err != nil {
				return
			}
		}
	}()
	go func() {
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
			if !ok || !s.appLoginValid(ctx, login) || ctx.Err() != nil || enc.Encode(event) != nil {
				return
			}
		}
	}()
	check := time.NewTicker(time.Second)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			if !s.appLoginValid(ctx, login) {
				return
			}
		}
	}
}
