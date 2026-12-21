package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hostedapp"
)

func (s *Server) taskApps(w http.ResponseWriter, r *http.Request) {
	serverTime := time.Now().UnixMicro()
	w.Header().Set("Cache-Control", "no-store")
	login, _ := sessionFromContext(r.Context())
	task, err := s.store.Task(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, 404, "task_not_found")
		return
	}
	if r.Method == http.MethodPost {
		var q struct {
			ID     string `json:"id"`
			Action string `json:"action"`
			Grant  string `json:"grant"`
		}
		if decodeJSONLimit(r, &q, 1024) != nil || (q.Action != "share" && q.Action != "revoke") {
			appError(w, hostedapp.ErrInvalid)
			return
		}
		if q.Action == "share" {
			if task.Status.Terminal() || task.ReadOnly {
				writeError(w, 403, "task_read_only")
				return
			}
			if s.rejectRetiredChannelTaskWrite(w, r, task.ID) {
				return
			}
		}
		if err = s.hostedApps.SetShare(login.OwnerID, task.ID, q.ID, q.Action == "share", q.Grant); err != nil {
			appError(w, err)
			return
		}
		s.publishTaskSharingEvent(r.Context(), task.ID, "app_grant_changed")
		s.audit(r, "task.app."+q.Action, "task", task.ID, map[string]any{"app_id": q.ID})
	}
	// The collapsed toolbar needs only a bit. SharedApps reads local grant
	// records without querying the runtime or enumerating environments.
	summary := r.Method == http.MethodGet && r.URL.Query().Get("summary") == "1"
	items, err := s.hostedApps.SharedApps(login.OwnerID, task.ID, !summary)
	if err != nil {
		appError(w, err)
		return
	}
	if summary {
		writeJSON(w, 200, map[string]bool{"shared": len(items) != 0})
		return
	}
	writeJSON(w, 200, map[string]any{"instances": items, "server_time_us": serverTime})
}

func appTools() []mcpTool {
	var tools []mcpTool
	for _, spec := range []struct{ name, description string }{
		{"app_list", "List only apps the owner has shared with this Task. Returns id and grant."},
		{"app_open", "Open a shared app with its current grant. Starts it if stopped, reuses this Turn’s session. Only one Task at a time (app_busy, no queue). Owner may interact concurrently. Returns session, next_sequence and 1280×800 app image."},
		{"app_status", "Check running state and this Turn's session and next_sequence. No container controls."},
		{"app_observe", "Read a fresh application image including related dialogs. No host desktop."},
		{"app_action", "Send one gesture with next_sequence as sequence. Returns updated image and next_sequence. Never replay uncertain input. click requires x,y,code 1 left/2 middle/3 right/4 up/5 down. move requires x,y. key uses X11 evdev code (Enter 36, S 39, Tab 23) and optional ctrl/shift/alt. text commits 1-64 printable characters."},
		{"app_close", "Release this Turn's session for another Task. Keeps the app running and shared."},
	} {
		fields := map[string]any{}
		var required []string
		if spec.name != "app_list" {
			fields["id"], fields["grant"] = mcpString(), mcpString()
			required = []string{"id", "grant"}
		}
		if spec.name == "app_close" || spec.name == "app_observe" || spec.name == "app_action" {
			fields["session"] = mcpString()
			required = append(required, "session")
		}
		if spec.name == "app_action" {
			fields["sequence"] = mcpInteger(1, 9007199254740991)
			flag := map[string]any{"type": "boolean"}
			fields["gesture"] = mcpObject(map[string]any{"type": mcpEnum("click", "move", "key", "text"), "code": mcpInteger(1, 135), "x": mcpInteger(0, 1279), "y": mcpInteger(0, 799), "text": map[string]any{"type": "string", "minLength": 1, "maxLength": 64}, "ctrl": flag, "shift": flag, "alt": flag}, "type")
			required = append(required, "sequence", "gesture")
		}
		tools = append(tools, mcpTool{Name: spec.name, Description: spec.description, InputSchema: mcpObject(fields, required...)})
	}
	return tools
}

func (s *Server) agentApp(ctx context.Context, claims agentapi.Claims, call app.AgentCallContext, name string, raw json.RawMessage) (any, error) {
	timeout := 30 * time.Second
	if name == "app_open" {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var args map[string]any
	var q hostedapp.TaskRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&args) != nil || args == nil || decodeCoreToolArguments(raw, &q) != nil {
		return nil, hostedapp.ErrInvalid
	}
	valid := false
	for _, tool := range appTools() {
		if tool.Name == name {
			valid = validateMCPOperation(args, tool.InputSchema) == nil
			break
		}
	}
	if !valid {
		return nil, hostedapp.ErrInvalid
	}
	active := func(ctx context.Context) bool {
		live, err := s.app.AgentCallContext(ctx, claims, true)
		return err == nil && claims.ExpiresAt.After(time.Now()) && s.app.AgentWriteAllowed(ctx, live)
	}
	owner, err := s.store.PrimaryOwnerID(ctx)
	if err != nil || !active(ctx) {
		return nil, hostedapp.ErrUnknown
	}
	var value any
	var frame []byte
	if name == "app_list" {
		items, err := s.hostedApps.SharedApps(owner, call.Task.ID, false)
		if err != nil {
			return nil, err
		}
		value = map[string]any{"instances": items}
	} else {
		result, err := s.hostedApps.TaskCall(ctx, owner, call.Task.ID, call.Turn.ID, name, q, active)
		if err == hostedapp.ErrBusy && result.BusyTask != "" && active(ctx) {
			// Use the same visibility boundary as task_get, including pet restrictions.
			if _, e := s.app.AgentCoreTaskGet(ctx, claims, result.BusyTask); e == nil {
				return nil, fmt.Errorf("%w (task_id=%s)", err, result.BusyTask)
			}
		}
		if err != nil {
			return nil, err
		}
		value, frame = result, result.Frame
		if name == "app_open" {
			// No durable sequence, global broadcast, grant, session or image.
			s.app.Hub().PublishTaskOnly(call.Task.ID, domain.Event{
				Type: "app_opened", AggregateID: call.Task.ID,
				Data: map[string]any{"task_id": call.Task.ID, "id": q.ID, "opened_at_us": result.Open.OpenedAt},
			})
		}
		if name == "app_close" {
			value = map[string]bool{"closed": true}
		}
	}
	data, _ := json.Marshal(value)
	content := []map[string]any{{"type": "text", "text": string(data)}}
	if len(frame) != 0 {
		content = append(content, map[string]any{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(frame)})
	}
	return map[string]any{"content": content}, nil
}
