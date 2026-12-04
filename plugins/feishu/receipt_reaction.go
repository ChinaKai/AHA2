package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

const receiptReactionTTL = 10 * time.Minute

type receiptReactions struct {
	mu        sync.Mutex
	expires   map[string]time.Time
	nextSweep time.Time
}

func (cache *receiptReactions) claim(messageID string, now time.Time) bool {
	if messageID == "" {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.expires == nil {
		cache.expires = make(map[string]time.Time)
	}
	if !now.Before(cache.nextSweep) {
		for id, expires := range cache.expires {
			if !now.Before(expires) {
				delete(cache.expires, id)
			}
		}
		cache.nextSweep = now.Add(time.Minute)
	}
	if now.Before(cache.expires[messageID]) {
		return false
	}
	cache.expires[messageID] = now.Add(receiptReactionTTL)
	return true
}

func sendReceiptReaction(ctx context.Context, client *lark.Client, messageID string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req := larkim.NewCreateMessageReactionReqBuilder().MessageId(messageID).
		Body(larkim.NewCreateMessageReactionReqBodyBuilder().
			ReactionType(larkim.NewEmojiBuilder().EmojiType("Get").Build()).Build()).Build()
	resp, err := client.Im.V1.MessageReaction.Create(ctx, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Feishu Get reaction request failed")
		return
	}
	// 231015 means Feishu is already processing a repeated reaction request.
	msg := strings.ToLower(resp.Msg)
	if resp.Success() || resp.Code == 231015 ||
		(strings.Contains(msg, "reaction") && strings.Contains(msg, "already exists")) ||
		strings.Contains(msg, "表情回复已存在") {
		return
	}
	fmt.Fprintf(os.Stderr, "Feishu Get reaction rejected (code %d)\n", resp.Code)
}
