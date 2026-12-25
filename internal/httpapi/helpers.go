package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type sessionContextKey struct{}
type agentClaimsContextKey struct{}

func sessionFromContext(ctx context.Context) (domain.Session, bool) {
	session, ok := ctx.Value(sessionContextKey{}).(domain.Session)
	return session, ok
}

func agentClaimsFromContext(ctx context.Context) (agentapi.Claims, bool) {
	claims, ok := ctx.Value(agentClaimsContextKey{}).(agentapi.Claims)
	return claims, ok
}

func (s *Server) withAgentCapability(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if s.agentCapabilities == nil {
			writeError(writer, http.StatusServiceUnavailable, "agent_api_unavailable")
			return
		}
		scheme, token, ok := strings.Cut(strings.TrimSpace(request.Header.Get("Authorization")), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			writeError(writer, http.StatusUnauthorized, "agent_capability_required")
			return
		}
		claims, err := s.agentCapabilities.Authenticate(strings.TrimSpace(token))
		if err != nil {
			writeError(writer, http.StatusUnauthorized, "agent_capability_invalid")
			return
		}
		ctx := context.WithValue(request.Context(), agentClaimsContextKey{}, claims)
		request = request.WithContext(ctx)
		if !s.authorizeAgentDomainRoute(writer, request, claims) {
			return
		}
		next.ServeHTTP(writer, request)
	})
}

// withOwnerOrAgentAuth accepts either an Owner session cookie or a Task-scoped
// Agent capability. It only authenticates: the handler must still verify that
// the capability's Task matches the Task in the request path.
func (s *Server) withOwnerOrAgentAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		scheme, token, ok := strings.Cut(strings.TrimSpace(request.Header.Get("Authorization")), " ")
		if ok && strings.EqualFold(scheme, "Bearer") && s.agentCapabilities != nil {
			if claims, err := s.agentCapabilities.Authenticate(strings.TrimSpace(token)); err == nil {
				ctx := context.WithValue(request.Context(), agentClaimsContextKey{}, claims)
				request = request.WithContext(ctx)
				if !s.authorizeAgentDomainRoute(writer, request, claims) {
					return
				}
				next.ServeHTTP(writer, request)
				return
			}
		}
		// No usable capability: fall back to the Owner session. A request with
		// neither credential, or with only an invalid one, gets 401 from withAuth.
		s.withAuth(next).ServeHTTP(writer, request)
	})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return s.withOwnerSession(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if unsafeMethod(request.Method) && !s.sameOrigin(request) {
			writeError(writer, http.StatusForbidden, "origin_rejected")
			return
		}
		if requireCSRF(writer, request) {
			next.ServeHTTP(writer, request)
		}
	}))
}

func (s *Server) withOwnerSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		cookie, err := request.Cookie(sessionCookieName)
		if err != nil {
			writeError(writer, http.StatusUnauthorized, "authentication_required")
			return
		}
		started := time.Now()
		session, err := s.auth.Authenticate(request.Context(), cookie.Value)
		store.RecordReadTime(request.Context(), "auth", started)
		if err != nil && !errors.Is(err, auth.ErrUnauthorized) {
			// Fail closed, but do not revoke a valid browser session on read failure.
			writeError(writer, http.StatusServiceUnavailable, "session_unavailable")
			return
		}
		if err != nil {
			clearSessionCookie(writer, s.secureCookie)
			writeError(writer, http.StatusUnauthorized, "authentication_required")
			return
		}
		next.ServeHTTP(writer, request.WithContext(context.WithValue(request.Context(), sessionContextKey{}, session)))
	})
}

func requireCSRF(w http.ResponseWriter, r *http.Request) bool {
	if !unsafeMethod(r.Method) {
		return true
	}
	session, ok := sessionFromContext(r.Context())
	if !ok || r.Header.Get("X-CSRF-Token") != session.CSRFToken {
		writeError(w, http.StatusForbidden, "csrf_rejected")
		return false
	}
	return true
}

func unsafeMethod(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

func (s *Server) sameOrigin(request *http.Request) bool {
	if !s.originValidationEnabled() {
		return true
	}
	origin := strings.TrimSpace(request.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	value, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(value.Host, request.Host)
}

func (s *Server) originValidationEnabled() bool {
	s.originPolicyMu.RLock()
	defer s.originPolicyMu.RUnlock()
	return s.validateOrigin
}

func (s *Server) setOriginValidation(enabled bool) {
	s.originPolicyMu.Lock()
	s.validateOrigin = enabled && !s.originStartupOverride
	s.originPolicyMu.Unlock()
}

func decodeJSON(request *http.Request, destination any) error {
	return decodeJSONLimit(request, destination, 1<<20)
}

func decodeJSONLimit(request *http.Request, destination any, limit int64) error {
	defer request.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(request.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return errors.New("request must contain one JSON object")
	}
	return nil
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		http.Error(writer, "response encoding failed", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_, _ = writer.Write(append(data, '\n'))
}

// writeErrorDetail adds the reason to the machine-readable code. A request body
// that fails to decode has a precise cause -- an unknown field, a wrong type --
// and callers cannot act on a bare code, so the decoder's message travels with it.
func writeErrorDetail(writer http.ResponseWriter, status int, code, message string) {
	writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": message})
}

func writeError(writer http.ResponseWriter, status int, code string) {
	writeJSON(writer, status, map[string]any{"ok": false, "error": code})
}

func setSessionCookie(writer http.ResponseWriter, token string, expiresAt time.Time, secure bool) {
	http.SetCookie(writer, &http.Cookie{
		Name: sessionCookieName, Value: token, Path: "/", Expires: expiresAt,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(writer http.ResponseWriter, secure bool) {
	http.SetCookie(writer, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}
