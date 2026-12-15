package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"time"
)

// defaultClaudeLivePoll is how often a stream-input Claude run asks the
// LiveInbox for new messages. Claude Code only reads a queued message at its
// next step boundary, so polling faster than this would not deliver sooner.
const defaultClaudeLivePoll = 500 * time.Millisecond

// claudeLiveReplayGrace is how long a run waits after a result for the replay
// of a message it already wrote. Claude Code replays a queued message when it
// starts the step that answers it, which takes seconds, not minutes.
const claudeLiveReplayGrace = 30 * time.Second

// claudeLiveInput feeds LiveInbox messages into a running Claude Code process
// started with --input-format stream-json --replay-user-messages.
//
// A claimed batch is written as one user message with its own uuid and stays
// outstanding until Claude Code replays that uuid, which is the only evidence
// that the CLI accepted it; it is then acknowledged as delivered. Whatever is
// still outstanding when the process ends is rolled back to the inbox.
//
// The first result seals admission. A batch racing the seal either has a
// registered UUID (and gets the replay window), or goes back to the inbox.
// Only the writer closes stdin, even when blocked sending a queued batch.
type claudeLiveInput struct {
	inbox       LiveInbox
	poll, grace time.Duration
	input       chan string
	stopClaims  context.CancelFunc
	closeInput  chan struct{}
	done        chan struct{}
	// Protected by claudeCompletion.mu until the writer and runner stop.
	outstanding map[string]LiveBatch
}

func newClaudeLiveInput(inbox LiveInbox, poll, grace time.Duration) *claudeLiveInput {
	if poll <= 0 {
		poll = defaultClaudeLivePoll
	}
	if grace <= 0 {
		grace = claudeLiveReplayGrace
	}
	return &claudeLiveInput{
		inbox: inbox, poll: poll, input: make(chan string),
		closeInput: make(chan struct{}), done: make(chan struct{}),
		grace: grace, outstanding: map[string]LiveBatch{},
	}
}

// claudeUserMessage encodes text as one stream-json user input line.
func claudeUserMessage(uuid, text string) string {
	encoded, _ := json.Marshal(map[string]any{
		"type": "user", "uuid": uuid,
		"message": map[string]any{"role": "user", "content": text},
	})
	return string(encoded) + "\n"
}

// newClaudeMessageUUID returns a random RFC 4122 version 4 UUID. Claude Code
// echoes the uuid of each replayed input message, so it must be unique per
// write.
func newClaudeMessageUUID() string {
	var value [16]byte
	_, _ = rand.Read(value[:])
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16])
}

func (live *claudeLiveInput) start(ctx context.Context, completion *claudeCompletion) {
	claims, stop := context.WithCancel(ctx)
	live.stopClaims = stop
	go func() {
		defer close(live.done)
		defer close(live.input)
		ticker := time.NewTicker(live.poll)
		defer ticker.Stop()
		for claims.Err() == nil {
			select {
			case <-claims.Done():
				continue
			case <-ticker.C:
				if claims.Err() != nil {
					break
				}
				batch, err := live.inbox.Claim(claims)
				if err != nil || len(batch.IDs) == 0 {
					continue
				}
				uuid := newClaudeMessageUUID()
				completion.mu.Lock()
				sealed := claims.Err() != nil
				if !sealed {
					live.outstanding[uuid] = batch
				}
				completion.mu.Unlock()
				if sealed {
					_ = live.inbox.Ack(context.WithoutCancel(ctx), batch, false)
					break
				}
				select {
				case live.input <- claudeUserMessage(uuid, batch.Text):
				case <-live.closeInput:
					return
				case <-ctx.Done():
					return
				}
			}
		}
		select {
		case <-live.closeInput:
		case <-ctx.Done():
		}
	}()
}

// The runner has drained stdout. Even a replay that arrived after stdin
// closed has now had a chance to acknowledge its batch.
func (live *claudeLiveInput) finish(ctx context.Context) {
	<-live.done
	for _, batch := range live.outstanding {
		_ = live.inbox.Ack(context.WithoutCancel(ctx), batch, false)
	}
}
