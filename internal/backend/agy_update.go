package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type agyPromptResult struct {
	StopReason string                     `json:"stopReason"`
	Usage      map[string]json.RawMessage `json:"usage"`
}

type agyUpdatePayload struct {
	Type    string          `json:"sessionUpdate"`
	Used    int64           `json:"used"`
	Size    int64           `json:"size"`
	Name    string          `json:"name"`
	ID      string          `json:"toolCallId"`
	Status  string          `json:"status"`
	Content json.RawMessage `json:"content"`
}

type agyUpdate struct {
	SessionID string           `json:"sessionId"`
	Update    agyUpdatePayload `json:"update"`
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
	turn.activity.observe(Event{Type: update.Type})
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
			if update.Type == "agent_thought_chunk" {
				turn.appendThought(content.Text)
			} else {
				turn.appendMessage(content.Text)
			}
		}
	case "usage_update":
		turn.contextUsed, turn.contextSize = update.Used, update.Size
		turn.emitUsage(nil)
		// usage_update closes one model step. Show what the step wrote now:
		// the next step may be a tool that keeps session/prompt open.
		turn.flushMessage()
	case "tool_call", "tool_call_update":
		if update.Type == "tool_call" {
			// A started tool ends the preceding assistant message. Updates
			// from earlier tools can arrive between chunks of the next one.
			turn.emitMessage(turn.takeMessage(), false)
		}
		turn.recordTool(update)
		eventType := "agent_command_started"
		switch update.Status {
		case "completed", "failed", "cancelled":
			eventType = "agent_command_finished"
		case "in_progress":
		default:
			if update.Type == "tool_call_update" {
				return nil
			}
		}
		toolName := turn.redact(update.Name)
		if tool := turn.tools[update.ID]; tool != nil && tool.name != "" {
			toolName = tool.name
		}
		turn.activity.observe(Event{Type: eventType, Data: map[string]any{"item_id": update.ID, "tool_name": toolName}})
		// Tool contents, titles and arguments may echo secrets or file data.
		// Only forward the identifier, name and status from a tool update.
		// A later update may omit the name; reuse the redacted name already
		// recorded for this toolCallId so the Round card keeps it.
		turn.sendEvent(eventType, map[string]any{
			"item_id": turn.redact(update.ID), "tool_name": toolName,
			"status": turn.redact(update.Status),
		})
	}
	return nil
}

// agyToolActivity keeps the last name and status seen for one toolCallId so a
// silent end_turn can still report what the Turn actually did.
type agyToolActivity struct {
	name   string
	status string
}

func (turn *agyTurn) recordTool(update agyUpdatePayload) {
	id := update.ID
	if id == "" {
		return
	}
	if turn.tools == nil {
		turn.tools = make(map[string]*agyToolActivity)
	}
	tool := turn.tools[id]
	if tool == nil {
		tool = &agyToolActivity{}
		turn.tools[id] = tool
		turn.toolOrder = append(turn.toolOrder, id)
	}
	if update.Name != "" {
		tool.name = turn.redact(update.Name)
	}
	if update.Status != "" {
		tool.status = turn.redact(update.Status)
	}
}

// toolActivitySummary describes the tool calls seen in this Turn. It returns an
// empty string when no tool ran, which keeps an empty end_turn a failure.
func (turn *agyTurn) toolActivitySummary() string {
	if len(turn.toolOrder) == 0 {
		return ""
	}
	type counts struct {
		total, completed, failed, other int
	}
	order := make([]string, 0, len(turn.toolOrder))
	byName := make(map[string]*counts)
	completedTotal := 0
	for _, id := range turn.toolOrder {
		tool := turn.tools[id]
		if tool == nil {
			continue
		}
		name := tool.name
		if name == "" {
			name = "未知工具"
		}
		entry := byName[name]
		if entry == nil {
			entry = &counts{}
			byName[name] = entry
			order = append(order, name)
		}
		entry.total++
		switch tool.status {
		case "completed":
			entry.completed++
			completedTotal++
		case "failed":
			entry.failed++
		default:
			entry.other++
		}
	}
	if len(order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		entry := byName[name]
		status := make([]string, 0, 3)
		if entry.completed > 0 {
			status = append(status, fmt.Sprintf("完成 %d", entry.completed))
		}
		if entry.failed > 0 {
			status = append(status, fmt.Sprintf("失败 %d", entry.failed))
		}
		if entry.other > 0 {
			status = append(status, fmt.Sprintf("未完成 %d", entry.other))
		}
		parts = append(parts, fmt.Sprintf("%s %d 次（%s）", name, entry.total, strings.Join(status, "、")))
	}
	if completedTotal == 0 {
		return fmt.Sprintf("agy 本轮以 end_turn 结束，但没有返回最终文本，且没有任何工具完成。工具调用：%s。请查看工具结果和工作区变更。", strings.Join(parts, "、"))
	}
	return fmt.Sprintf("agy 本轮以 end_turn 结束，但没有返回最终文本。工具调用：%s。请查看工具结果和工作区变更。", strings.Join(parts, "、"))
}

// hasCompletedTool reports whether at least one tool reached the completed
// state. Only then does a silent end_turn count as a successful Turn.
func (turn *agyTurn) hasCompletedTool() bool {
	for _, tool := range turn.tools {
		if tool != nil && tool.status == "completed" {
			return true
		}
	}
	return false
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

// tokenPrefixHold is the length of a possible credential prefix at the end of
// text. That tail stays hidden until the next chunk shows whether it is one.
func (turn *agyTurn) tokenPrefixHold(text string) int {
	for size := min(len(turn.agentToken)-1, len(text)); size > 0; size-- {
		if strings.HasSuffix(text, turn.agentToken[:size]) {
			return size
		}
	}
	return 0
}

func (turn *agyTurn) appendThought(chunk string) {
	text := turn.redact(turn.thoughtTail + chunk)
	hold := turn.tokenPrefixHold(text)
	turn.thoughtTail = text[len(text)-hold:]
	turn.emitThought(text[:len(text)-hold])
}

func (turn *agyTurn) emitThought(text string) {
	if text != "" {
		turn.sendEvent("agent_reasoning", map[string]any{"text": text, "reasoning": true})
	}
}

// appendMessage buffers assistant text and restarts the quiet window. The
// buffer stays the source of Result.Reply; flushing only shows a copy.
func (turn *agyTurn) appendMessage(chunk string) {
	turn.messageMu.Lock()
	defer turn.messageMu.Unlock()
	turn.message.WriteString(chunk)
	delay := turn.flushDelay
	if delay <= 0 {
		delay = defaultAgyMessageFlushDelay
	}
	if turn.flushTimer == nil {
		turn.flushTimer = time.AfterFunc(delay, turn.flushMessage)
	} else {
		turn.flushTimer.Reset(delay)
	}
}

// flushMessage shows the current segment as the Turn's stream placeholder
// (final=false, intermediate=false). The service keeps one placeholder per
// Turn and removes it when the segment becomes a durable update at a tool
// start or failure, or when the final reply is stored, so the text is never
// shown twice. The buffer is not cleared: Result.Reply still gets all of it.
func (turn *agyTurn) flushMessage() {
	turn.messageMu.Lock()
	defer turn.messageMu.Unlock()
	text := turn.redact(turn.message.String())
	text = strings.TrimSpace(text[:len(text)-turn.tokenPrefixHold(text)])
	if text == "" || text == turn.streamed {
		return
	}
	turn.streamed = text
	turn.sendEvent("agent_message", map[string]any{"text": text, "final": false, "intermediate": false, "streaming": true})
}

func (turn *agyTurn) stopMessageFlush() {
	turn.messageMu.Lock()
	defer turn.messageMu.Unlock()
	if turn.flushTimer != nil {
		turn.flushTimer.Stop()
	}
}

func (turn *agyTurn) takeMessage() string {
	turn.messageMu.Lock()
	defer turn.messageMu.Unlock()
	text := strings.TrimSpace(turn.redact(turn.message.String()))
	turn.message.Reset()
	turn.streamed = ""
	if turn.flushTimer != nil {
		turn.flushTimer.Stop()
	}
	return text
}

func (turn *agyTurn) emitMessage(text string, final bool) {
	if text != "" {
		turn.sendEvent("agent_message", map[string]any{"text": text, "final": final, "intermediate": !final})
	}
}
