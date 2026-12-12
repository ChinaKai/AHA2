package backend

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// agyHangRunner is a fake agy whose session/prompt runs the given script and
// then never answers until session/cancel arrives. It records the prompt
// blocks and whether a cancel was sent.
type agyHangRunner struct {
	mu        sync.Mutex
	prompt    []map[string]string
	cancelled bool
	script    func(update func(kind string, data map[string]any))
	// answer, when set, answers session/prompt right after the script.
	answer string
}

func (fake *agyHangRunner) runner(t *testing.T) *agyTestRunner {
	return &agyTestRunner{run: func(_ context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
		update := func(kind string, data map[string]any) {
			data["sessionUpdate"] = kind
			agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{"sessionId": "s1", "update": data}})
		}
		var promptID json.RawMessage
		for line := range command.Input {
			var message agyWireMessage
			if err := json.Unmarshal([]byte(line), &message); err != nil {
				return workspace.Result{}, err
			}
			var result any = map[string]any{}
			switch message.Method {
			case "initialize":
				result = map[string]any{"protocolVersion": 1}
			case "session/new":
				result = map[string]any{"sessionId": "s1", "modes": map[string]any{"availableModes": []agyMode{{ID: "default"}}}}
			case "session/prompt":
				promptID = message.ID
				var params struct {
					Prompt []map[string]string `json:"prompt"`
				}
				_ = json.Unmarshal(message.Params, &params)
				fake.mu.Lock()
				fake.prompt = params.Prompt
				fake.mu.Unlock()
				go func() {
					fake.script(update)
					if fake.answer != "" {
						agyTestEncode(t, onLine, agyRPCMessage{ID: promptID, Result: map[string]string{"stopReason": fake.answer}})
					}
				}()
				continue
			case "session/cancel":
				fake.mu.Lock()
				fake.cancelled = true
				fake.mu.Unlock()
				agyTestEncode(t, onLine, agyRPCMessage{ID: promptID, Result: map[string]string{"stopReason": "cancelled"}})
				continue
			}
			agyTestEncode(t, onLine, agyRPCMessage{ID: message.ID, Result: result})
		}
		return workspace.Result{}, nil
	}}
}

type agyEventLog struct {
	mu     sync.Mutex
	events []Event
}

func (log *agyEventLog) add(event Event) {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.events = append(log.events, event)
}

func (log *agyEventLog) snapshot() []Event {
	log.mu.Lock()
	defer log.mu.Unlock()
	return append([]Event(nil), log.events...)
}

func messageKind(event Event) string {
	final, _ := event.Data["final"].(bool)
	intermediate, _ := event.Data["intermediate"].(bool)
	streaming, _ := event.Data["streaming"].(bool)
	switch {
	case final && !intermediate:
		return "final"
	case intermediate && !final:
		return "update"
	case streaming && !final && !intermediate:
		return "stream"
	default:
		return "unclassified"
	}
}

// The task-1098 scenario: the model starts a command that agy moves to the
// background, the command never exits, and the model writes its final reply.
// session/prompt stays open. The reply must be visible right away, the
// watchdog must name the stuck tool, and the tool idle limit must cancel the
// Turn (session/cancel) with the reply still in Result.Reply.
func TestAgyACPShowsReplyWhileABackgroundToolHangs(t *testing.T) {
	fake := &agyHangRunner{script: func(update func(string, map[string]any)) {
		update("tool_call", map[string]any{"toolCallId": "bg-1", "name": "run_command", "status": "in_progress"})
		update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": "已经完成，"}})
		update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": "结论如下。"}})
		update("usage_update", map[string]any{"used": 10, "size": 100})
	}}
	log := &agyEventLog{}
	started := time.Now()
	result, err := (Agy{IdleTimeout: 400 * time.Millisecond, ToolIdleTimeout: 1500 * time.Millisecond, MessageFlushDelay: time.Hour}).Execute(
		context.Background(),
		Request{Runner: fake.runner(t), WorkDir: "/task", Filesystem: "danger-full-access", Approval: "never"},
		log.add,
	)
	elapsed := time.Since(started)
	if !errors.Is(err, ErrBackendToolIdleTimeout) || errors.Is(err, ErrBackendIdleTimeout) {
		t.Fatalf("err = %v, want only ErrBackendToolIdleTimeout", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("tool idle timeout took %s", elapsed)
	}
	const reply = "已经完成，结论如下。"
	if result.Reply != reply {
		t.Fatalf("Result.Reply = %q, want the text shown before the hang", result.Reply)
	}
	fake.mu.Lock()
	cancelled, prompt := fake.cancelled, fake.prompt
	fake.mu.Unlock()
	if !cancelled {
		t.Fatal("the tool idle timeout did not send session/cancel")
	}
	if len(prompt) != 2 || prompt[1]["text"] != agyBackgroundTaskHint || strings.Contains(prompt[0]["text"], "后台") {
		t.Fatalf("prompt blocks = %#v", prompt)
	}

	var messages []string
	var stalled, timeout Event
	resumed := false
	for _, event := range log.snapshot() {
		switch event.Type {
		case "agent_message":
			messages = append(messages, messageKind(event)+":"+event.Data["text"].(string))
		case "agent_stalled":
			if stalled.Type == "" {
				stalled = event
			}
		case "agent_idle_timeout":
			timeout = event
		case "agent_resumed":
			resumed = true
		}
	}
	// Shown once as the stream placeholder when the model step ended, then
	// once as a durable update when the cancelled Turn failed. The service
	// replaces the placeholder with the update, so the text appears once.
	want := []string{"stream:" + reply, "update:" + reply}
	if strings.Join(messages, "|") != strings.Join(want, "|") {
		t.Fatalf("messages = %q, want %q", messages, want)
	}
	if stalled.Data["active_tool_count"] != 1 || stalled.Data["tool_name"] != "run_command" ||
		stalled.Data["reply_produced"] != true || !strings.Contains(stalled.Data["message"].(string), "run_command") {
		t.Fatalf("stall event = %#v", stalled.Data)
	}
	if tools, _ := stalled.Data["active_tools"].([]string); len(tools) != 1 || tools[0] != "run_command" {
		t.Fatalf("stall active_tools = %#v", stalled.Data["active_tools"])
	}
	if timeout.Data["timeout_reason"] != "active_tool_idle_timeout" || timeout.Data["active_tool_count"] != 1 ||
		timeout.Data["tool_name"] != "run_command" {
		t.Fatalf("timeout event = %#v", timeout.Data)
	}
	if resumed {
		t.Fatal("a silent hang reported agent_resumed")
	}
}

// Text that pauses without a usage_update is shown after the quiet window.
// An end_turn with no further text still returns the whole reply, and the
// final event carries it exactly once.
func TestAgyACPFlushesTextAfterTheQuietWindowAndKeepsTheReply(t *testing.T) {
	const token = "synthetic-test-secret"
	shown := make(chan struct{})
	fake := &agyHangRunner{answer: "end_turn"}
	log := &agyEventLog{}
	emit := func(event Event) {
		log.add(event)
		if event.Type == "agent_message" && messageKind(event) == "stream" && strings.Contains(event.Data["text"].(string), "第二段") {
			close(shown)
		}
	}
	fake.script = func(update func(string, map[string]any)) {
		chunk := func(text string) {
			update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": text}})
		}
		chunk("第一段 synthetic-")
		time.Sleep(300 * time.Millisecond)
		chunk("test-secret 第二段")
		select {
		case <-shown:
		case <-time.After(5 * time.Second):
		}
		// The same text again after a model step: no second placeholder.
		update("usage_update", map[string]any{"used": 1, "size": 100})
	}
	result, err := (Agy{MessageFlushDelay: 50 * time.Millisecond}).Execute(
		context.Background(),
		Request{Runner: fake.runner(t), WorkDir: "/task", Filesystem: "danger-full-access", Approval: "never",
			Environment: map[string]string{"AHA2_AGENT_API_TOKEN": token}},
		emit,
	)
	const reply = "第一段 [redacted] 第二段"
	if err != nil || result.Reply != reply {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	var messages []string
	for _, event := range log.snapshot() {
		if event.Type != "agent_message" {
			continue
		}
		text := event.Data["text"].(string)
		if strings.Contains(text, "synthetic") || strings.Contains(text, token) {
			t.Fatalf("a flushed message exposed a credential prefix: %q", text)
		}
		messages = append(messages, messageKind(event)+":"+text)
	}
	// The first pause holds back the possible credential prefix.
	want := []string{"stream:第一段", "stream:" + reply, "final:" + reply}
	if strings.Join(messages, "|") != strings.Join(want, "|") {
		t.Fatalf("messages = %q, want %q", messages, want)
	}
}

// task-1098 review S1: an in_progress update that omits the name must not
// blank the tool name the Round card already shows; the name stays redacted.
func TestAgyACPToolUpdateWithoutNameKeepsTheRecordedName(t *testing.T) {
	const token = "synthetic-test-secret"
	fake := &agyHangRunner{answer: "end_turn", script: func(update func(string, map[string]any)) {
		update("tool_call", map[string]any{"toolCallId": "t1", "name": "run_command " + token, "status": "pending"})
		update("tool_call_update", map[string]any{"toolCallId": "t1", "status": "in_progress"})
		update("tool_call_update", map[string]any{"toolCallId": "t1", "status": "completed"})
		update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": "ok"}})
	}}
	log := &agyEventLog{}
	if _, err := (Agy{MessageFlushDelay: time.Hour}).Execute(context.Background(), Request{
		Runner: fake.runner(t), WorkDir: "/task", Filesystem: "danger-full-access", Approval: "never",
		Environment: map[string]string{"AHA2_AGENT_API_TOKEN": token},
	}, log.add); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, event := range log.snapshot() {
		if event.Type == "agent_command_started" || event.Type == "agent_command_finished" {
			names = append(names, event.Type+"="+event.Data["tool_name"].(string))
		}
	}
	want := []string{"agent_command_started=run_command [redacted]", "agent_command_started=run_command [redacted]", "agent_command_finished=run_command [redacted]"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("tool names = %q, want %q", names, want)
	}
}
