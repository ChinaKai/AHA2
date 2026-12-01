package backend

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

type agyPromptResult struct {
	StopReason string                     `json:"stopReason"`
	Usage      map[string]json.RawMessage `json:"usage"`
}

type agyUpdate struct {
	SessionID string `json:"sessionId"`
	Update    struct {
		Type    string          `json:"sessionUpdate"`
		Used    int64           `json:"used"`
		Size    int64           `json:"size"`
		Name    string          `json:"name"`
		ID      string          `json:"toolCallId"`
		Status  string          `json:"status"`
		Content json.RawMessage `json:"content"`
	} `json:"update"`
}

func (turn *agyTurn) handleUpdate(ctx context.Context, message agyWireMessage) error {
	if len(message.ID) > 0 && string(message.ID) != "null" {
		if message.Method == "session/request_permission" {
			return turn.handlePermission(ctx, message)
		}
		return turn.rpc.send(ctx, agyRPCMessage{
			ID: message.ID, Error: &agyRPCError{Code: -32601, Message: "method not found"},
		})
	}
	if message.Method != "session/update" {
		return nil
	}
	var params agyUpdate
	if json.Unmarshal(message.Params, &params) != nil || params.Update.Type == "" {
		return errors.New("invalid ACP session/update")
	}
	// session/load replays the transcript via session/update. Those messages
	// belong to the previous Turn and must not enter this Turn's output.
	if !turn.prompting || params.SessionID != turn.sessionID {
		return nil
	}
	update := params.Update
	select {
	case turn.activity <- update.Type:
	default:
	}
	switch update.Type {
	case "agent_message_chunk", "agent_thought_chunk":
		var content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(update.Content, &content) != nil {
			return errors.New("invalid ACP message chunk")
		}
		if content.Type == "text" {
			turn.appendText(update.Type == "agent_thought_chunk", content.Text)
		}
	case "usage_update":
		turn.contextUsed, turn.contextSize = update.Used, update.Size
		turn.emitUsage(nil)
	case "tool_call", "tool_call_update":
		eventType := "agent_command_started"
		if update.Type == "tool_call_update" {
			if update.Status != "completed" && update.Status != "failed" {
				return nil
			}
			eventType = "agent_command_finished"
		}
		// Tool contents, titles and arguments may echo secrets or file data.
		// Only forward the identifier, name and status from a tool update.
		turn.sendEvent(eventType, map[string]any{
			"item_id": turn.redact(update.ID), "tool_name": turn.redact(update.Name),
			"status": turn.redact(update.Status),
		})
	}
	return nil
}

func (turn *agyTurn) emitUsage(tokens map[string]json.RawMessage) {
	usage := make(map[string]any)
	for source, target := range map[string]string{
		"inputTokens": "input_tokens", "outputTokens": "output_tokens",
		"cachedReadTokens": "cached_input_tokens", "cachedWriteTokens": "cache_creation_input_tokens",
		"thoughtTokens": "reasoning_output_tokens", "totalTokens": "total_tokens",
	} {
		var count int64
		if value, ok := tokens[source]; ok && json.Unmarshal(value, &count) == nil {
			usage[target] = count
		}
	}
	if turn.contextSize > 0 {
		usage["context_used_tokens"] = turn.contextUsed
		usage["context_window"] = turn.contextSize
	}
	if len(usage) > 0 {
		turn.sendEvent("agent_usage", map[string]any{"usage": usage})
	}
}

func (turn *agyTurn) sendEvent(kind string, data map[string]any) {
	if turn.emit != nil {
		turn.emitMu.Lock()
		defer turn.emitMu.Unlock()
		turn.emit(Event{Type: kind, Data: data})
	}
}

func (turn *agyTurn) redact(text string) string {
	if turn.agentToken == "" {
		return text
	}
	return strings.ReplaceAll(text, turn.agentToken, "[redacted]")
}

func (turn *agyTurn) appendText(reasoning bool, chunk string) {
	tail := &turn.textTail
	if reasoning {
		tail = &turn.thoughtTail
	}
	text := turn.redact(*tail + chunk)
	// Hold a possible credential prefix until its next chunk arrives.
	hold := 0
	for size := min(len(turn.agentToken)-1, len(text)); size > 0; size-- {
		if strings.HasSuffix(text, turn.agentToken[:size]) {
			hold = size
			break
		}
	}
	*tail = text[len(text)-hold:]
	turn.emitText(reasoning, text[:len(text)-hold])
}

func (turn *agyTurn) flushText() {
	turn.emitText(false, turn.textTail)
	turn.emitText(true, turn.thoughtTail)
}

func (turn *agyTurn) emitText(reasoning bool, text string) {
	if text == "" {
		return
	}
	if reasoning {
		turn.sendEvent("agent_reasoning", map[string]any{"text": text, "reasoning": true})
		return
	}
	turn.reply.WriteString(text)
	turn.sendEvent("agent_message", map[string]any{"text": turn.reply.String()})
}
