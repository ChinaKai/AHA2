package backend

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Third-party gateway models (codex-glm-5.4 and similar) send agentMessage
// items without a phase, and app-server reports thread/tokenUsage/updated a few
// milliseconds later, before turn/completed. The usage update must not demote
// the pending message: it is the final answer.
func TestCodexAppServerTokenUsageKeepsUnphasedReplyPending(t *testing.T) {
	t.Parallel()
	session, events := newCodexNotificationSession("turn-1")
	steps := []struct{ method, params string }{
		{"item/completed", `{"turnId":"turn-1","item":{"type":"agentMessage","id":"m1","text":"final from gateway"}}`},
		{"thread/tokenUsage/updated", `{"turnId":"turn-1","tokenUsage":{"total":{"inputTokens":10,"outputTokens":3,"totalTokens":13}}}`},
		{"turn/completed", `{"turn":{"id":"turn-1","status":"completed"}}`},
	}
	for _, step := range steps {
		if err := handleCodexNotification(session, step.method, step.params); err != nil {
			t.Fatalf("%s: %v", step.method, err)
		}
	}
	if session.reply != "final from gateway" {
		t.Fatalf("reply = %q, events = %#v", session.reply, *events)
	}
	messages := codexEventsOfType(*events, "agent_message")
	if len(messages) != 1 || messages[0].Data["final"] != true || messages[0].Data["intermediate"] != false {
		t.Fatalf("unphased answer classification = %#v", messages)
	}
	if usage := codexEventsOfType(*events, "agent_usage"); len(usage) != 1 {
		t.Fatalf("usage events = %#v", usage)
	}
}

// A later tool, reasoning or message item still marks the earlier unphased
// message as an update, even with a usage update in between.
func TestCodexAppServerUnphasedMessageBecomesIntermediateOnLaterItems(t *testing.T) {
	t.Parallel()
	usage := `{"turnId":"turn-1","tokenUsage":{"total":{"totalTokens":5}}}`
	for name, later := range map[string]string{
		"commandExecution": `{"turnId":"turn-1","item":{"type":"commandExecution","id":"c1","command":"ls","status":"in_progress"}}`,
		"mcpToolCall":      `{"turnId":"turn-1","item":{"type":"mcpToolCall","id":"c2","tool":"inbox_wait","status":"in_progress"}}`,
		"dynamicToolCall":  `{"turnId":"turn-1","item":{"type":"dynamicToolCall","id":"c3","tool":"x","status":"in_progress"}}`,
		"reasoning":        `{"turnId":"turn-1","item":{"type":"reasoning","id":"r1","summary":["thinking"]}}`,
		"agentMessage":     `{"turnId":"turn-1","item":{"type":"agentMessage","id":"m2","text":"done"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			session, events := newCodexNotificationSession("turn-1")
			method := "item/completed"
			if name != "reasoning" && name != "agentMessage" {
				method = "item/started"
			}
			for _, step := range []struct{ method, params string }{
				{"item/completed", `{"turnId":"turn-1","item":{"type":"agentMessage","id":"m1","text":"working on it"}}`},
				{"thread/tokenUsage/updated", usage},
				{method, later},
				{"thread/tokenUsage/updated", usage},
				{"turn/completed", `{"turn":{"id":"turn-1","status":"completed"}}`},
			} {
				if err := handleCodexNotification(session, step.method, step.params); err != nil {
					t.Fatalf("%s: %v", step.method, err)
				}
			}
			messages := codexEventsOfType(*events, "agent_message")
			if len(messages) == 0 || messages[0].Data["text"] != "working on it" ||
				messages[0].Data["intermediate"] != true || messages[0].Data["final"] != false {
				t.Fatalf("first message classification = %#v", messages)
			}
			if name == "agentMessage" {
				if session.reply != "done" || len(messages) != 2 || messages[1].Data["final"] != true {
					t.Fatalf("reply = %q messages = %#v", session.reply, messages)
				}
			} else if session.reply != "" {
				t.Fatalf("an update became the reply: %q", session.reply)
			}
		})
	}
}

func codexEventsOfType(events []Event, eventType string) []Event {
	matched := []Event{}
	for _, event := range events {
		if event.Type == eventType {
			matched = append(matched, event)
		}
	}
	return matched
}

// unphasedUsageAppServer answers a turn the way a third-party gateway does:
// one unphased agentMessage, then a usage update, then turn/completed.
type unphasedUsageAppServer struct{}

func (unphasedUsageAppServer) StreamsInput() bool { return true }

func (unphasedUsageAppServer) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	for {
		select {
		case <-ctx.Done():
			return workspace.Result{ExitCode: 1}, ctx.Err()
		case line, ok := <-command.Input:
			if !ok {
				return workspace.Result{ExitCode: 0}, nil
			}
			var message struct {
				ID     *int64 `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal([]byte(line), &message) != nil || message.ID == nil {
				continue
			}
			id := itoa(*message.ID)
			switch message.Method {
			case "initialize":
				onLine(`{"id":` + id + `,"result":{"userAgent":"fake"}}`)
			case "thread/start", "thread/resume":
				onLine(`{"id":` + id + `,"result":{"thread":{"id":"thread-gw"}}}`)
			case "turn/start":
				onLine(`{"id":` + id + `,"result":{"turn":{"id":"turn-gw"}}}`)
				onLine(`{"method":"item/completed","params":{"threadId":"thread-gw","turnId":"turn-gw","item":{"type":"agentMessage","id":"a1","text":"GATEWAY-ANSWER"}}}`)
				onLine(`{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-gw","turnId":"turn-gw","tokenUsage":{"total":{"inputTokens":7,"outputTokens":2,"totalTokens":9}}}}`)
				onLine(`{"method":"turn/completed","params":{"threadId":"thread-gw","turn":{"id":"turn-gw","status":"completed"}}}`)
			}
		}
	}
}

// End to end through Execute: before the fix this Turn failed with
// "codex returned no agent message".
func TestCodexLiveUnphasedReplySurvivesTokenUsage(t *testing.T) {
	t.Parallel()
	events := []Event{}
	result, err := (Codex{LivePoll: time.Millisecond}).Execute(
		context.Background(), newLiveCodexRequest(unphasedUsageAppServer{}, newFakeLiveInbox()),
		func(event Event) { events = append(events, event) },
	)
	if err != nil {
		t.Fatalf("err = %v events = %#v", err, events)
	}
	if result.Reply != "GATEWAY-ANSWER" {
		t.Fatalf("reply = %q", result.Reply)
	}
	messages := codexEventsOfType(events, "agent_message")
	if len(messages) != 1 || messages[0].Data["final"] != true {
		t.Fatalf("messages = %#v", messages)
	}
}

type codexExecUnphasedErrorRunner struct{}

func (codexExecUnphasedErrorRunner) Run(_ context.Context, _ workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	onLine(`{"type":"thread.started","thread_id":"session-unphased-error"}`)
	onLine(`{"type":"item.completed","item":{"type":"agent_message","text":"answer"}}`)
	onLine(`{"type":"error","message":"Reconnecting... 1/5"}`)
	onLine(`{"type":"turn.completed","usage":{"input_tokens":1}}`)
	return workspace.Result{ExitCode: 0}, nil
}

// The exec path closes the turn with turn.completed (agent_usage), which makes
// the pending message final. A provider retry notice in between must not
// demote it, or a successful Turn would fail with no agent message.
func TestCodexExecUnphasedReplySurvivesProviderNotice(t *testing.T) {
	t.Parallel()
	messages := []Event{}
	result, err := (Codex{}).Execute(
		context.Background(),
		Request{Runner: codexExecUnphasedErrorRunner{}, WorkDir: t.TempDir()},
		func(event Event) {
			if event.Type == "agent_message" {
				messages = append(messages, event)
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reply != "answer" || len(messages) != 1 || messages[0].Data["final"] != true {
		t.Fatalf("result = %#v messages = %#v", result, messages)
	}
}

// A failed or interrupted Turn has no answer. Its partial unphased text must
// stay visible as an update: a final event is not stored as one, so marking it
// final would lose the text the owner already saw stream in.
func TestCodexAppServerFailedTurnKeepsUnphasedTextAsUpdate(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"failed", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			session, events := newCodexNotificationSession("turn-1")
			for _, step := range []struct{ method, params string }{
				{"item/completed", `{"turnId":"turn-1","item":{"type":"agentMessage","id":"m1","text":"partial work"}}`},
				{"thread/tokenUsage/updated", `{"turnId":"turn-1","tokenUsage":{"total":{"totalTokens":5}}}`},
			} {
				if err := handleCodexNotification(session, step.method, step.params); err != nil {
					t.Fatal(err)
				}
			}
			err := handleCodexNotification(session, "turn/completed", `{"turn":{"id":"turn-1","status":"`+status+`"}}`)
			if err == nil {
				t.Fatalf("%s turn returned no error", status)
			}
			messages := codexEventsOfType(*events, "agent_message")
			if len(messages) != 1 || messages[0].Data["text"] != "partial work" ||
				messages[0].Data["intermediate"] != true || messages[0].Data["final"] != false {
				t.Fatalf("partial text classification = %#v", messages)
			}
			if session.reply != "" {
				t.Fatalf("a %s Turn produced a reply: %q", status, session.reply)
			}
		})
	}
}

type codexExecFailureRunner struct {
	lines  []string
	result workspace.Result
	err    error
}

func (runner codexExecFailureRunner) Run(_ context.Context, _ workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	for _, line := range runner.lines {
		onLine(line)
	}
	return runner.result, runner.err
}

// codex exec: turn.failed, a failed exit and a cancelled run all end without
// an answer, so the pending unphased text is an update, never final.
func TestCodexExecFailedTurnKeepsUnphasedTextAsUpdate(t *testing.T) {
	t.Parallel()
	started := `{"type":"thread.started","thread_id":"session-failed"}`
	partial := `{"type":"item.completed","item":{"type":"agent_message","text":"partial work"}}`
	failed := `{"type":"turn.failed","error":{"message":"upstream 500"}}`
	completed := `{"type":"turn.completed","usage":{"input_tokens":1}}`
	for name, runner := range map[string]codexExecFailureRunner{
		"turn.failed then exit 1": {lines: []string{started, partial, failed}, result: workspace.Result{ExitCode: 1}},
		"turn.failed with exit 0": {lines: []string{started, partial, failed}},
		"retry then exit 1":       {lines: []string{started, partial, `{"type":"error","message":"Reconnecting... 1/5"}`}, result: workspace.Result{ExitCode: 1}},
		"non-zero exit":           {lines: []string{started, partial}, result: workspace.Result{ExitCode: 2}},
		"cancelled":               {lines: []string{started, partial}, result: workspace.Result{ExitCode: 1}, err: context.Canceled},
		// turn.completed does not settle the answer: the process result does.
		"turn.completed then exit 1":    {lines: []string{started, partial, completed}, result: workspace.Result{ExitCode: 1}},
		"turn.completed then cancelled": {lines: []string{started, partial, completed}, result: workspace.Result{ExitCode: 1}, err: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			messages := []Event{}
			_, err := (Codex{}).Execute(context.Background(), Request{Runner: runner, WorkDir: t.TempDir()}, func(event Event) {
				if event.Type == "agent_message" {
					messages = append(messages, event)
				}
			})
			if err == nil {
				t.Fatal("a failed Turn returned no error")
			}
			if len(messages) != 1 || messages[0].Data["text"] != "partial work" ||
				messages[0].Data["intermediate"] != true || messages[0].Data["final"] != false {
				t.Fatalf("partial text classification = %#v", messages)
			}
		})
	}
}

// An app-server Turn that stops without turn/completed (the process exits)
// also keeps the partial text as an update.
func TestCodexLiveUnphasedTextSurvivesProcessExitAsUpdate(t *testing.T) {
	t.Parallel()
	events := []Event{}
	_, err := (Codex{LivePoll: time.Millisecond}).Execute(
		context.Background(), newLiveCodexRequest(exitingUnphasedAppServer{}, newFakeLiveInbox()),
		func(event Event) { events = append(events, event) },
	)
	if err == nil {
		t.Fatal("an app-server exit before turn/completed returned no error")
	}
	// The adapter recovers once after a process exit, so each attempt may
	// surface its partial text; none of them may be final.
	messages := codexEventsOfType(events, "agent_message")
	if len(messages) == 0 {
		t.Fatal("the partial text was dropped")
	}
	for _, message := range messages {
		if message.Data["text"] != "PARTIAL" || message.Data["final"] != false || message.Data["intermediate"] != true {
			t.Fatalf("messages = %#v", messages)
		}
	}
}

type exitingUnphasedAppServer struct{}

func (exitingUnphasedAppServer) StreamsInput() bool { return true }

func (exitingUnphasedAppServer) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	for {
		select {
		case <-ctx.Done():
			return workspace.Result{ExitCode: 1}, ctx.Err()
		case line, ok := <-command.Input:
			if !ok {
				return workspace.Result{ExitCode: 0}, nil
			}
			var message struct {
				ID     *int64 `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal([]byte(line), &message) != nil || message.ID == nil {
				continue
			}
			id := itoa(*message.ID)
			switch message.Method {
			case "initialize":
				onLine(`{"id":` + id + `,"result":{"userAgent":"fake"}}`)
			case "thread/start", "thread/resume":
				onLine(`{"id":` + id + `,"result":{"thread":{"id":"thread-exit"}}}`)
			case "turn/start":
				onLine(`{"id":` + id + `,"result":{"turn":{"id":"turn-exit"}}}`)
				onLine(`{"method":"item/completed","params":{"threadId":"thread-exit","turnId":"turn-exit","item":{"type":"agentMessage","id":"a1","text":"PARTIAL"}}}`)
				return workspace.Result{ExitCode: 3, Stderr: "crashed"}, nil
			}
		}
	}
}
