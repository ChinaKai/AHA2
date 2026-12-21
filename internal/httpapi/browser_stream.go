package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/coder/websocket"
)

type browserStreamMessage struct {
	Type   string               `json:"type"`
	CSRF   string               `json:"csrf"`
	Seq    uint32               `json:"seq"`
	Width  int                  `json:"width"`
	Height int                  `json:"height"`
	Action browserActionPayload `json:"action"`
}

func (s *Server) browserStream(w http.ResponseWriter, r *http.Request) {
	origin, err := url.Parse(r.Header.Get("Origin"))
	session, ok := sessionFromContext(r.Context())
	if !ok || err != nil || (origin.Scheme != "https" && origin.Scheme != "http") || !strings.EqualFold(origin.Host, r.Host) ||
		origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		writeError(w, 403, "origin_rejected")
		return
	}
	svc := s.browserServiceOrError(w)
	if svc == nil {
		return
	}
	view, err := svc.OwnerView(r.Context(), r.PathValue("id"), r.PathValue("tab"))
	if err != nil {
		writeBrowserFailure(w, err)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(32 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	handshake, stop := context.WithTimeout(ctx, 5*time.Second)
	kind, raw, err := ws.Read(handshake)
	stop()
	var start browserStreamMessage
	if err != nil || kind != websocket.MessageText || json.Unmarshal(raw, &start) != nil || start.Type != "start" ||
		session.CSRFToken == "" || subtle.ConstantTimeCompare([]byte(start.CSRF), []byte(session.CSRFToken)) != 1 {
		return
	}
	allowed := func() bool {
		current, err := s.store.SessionByTokenHash(ctx, session.TokenHash)
		return err == nil && current.ID == session.ID && current.RevokedAt.IsZero() && current.ExpiresAt.After(time.Now()) && view.Check(ctx) == nil
	}
	if !allowed() {
		return
	}
	write := func(kind websocket.MessageType, payload []byte) bool {
		deadline, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		return ws.Write(deadline, kind, payload) == nil
	}
	var wg sync.WaitGroup
	defer func() { cancel(); ws.CloseNow(); wg.Wait() }()
	// Keep reading even during input or a blocked write so disconnect cancels
	// the host immediately. Never continue a gesture after overflow or failure.
	acks := make(chan uint32, 1)
	inputs := make(chan browserStreamMessage, 8)
	pongs := make(chan struct{}, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer cancel()
		for {
			kind, raw, err := ws.Read(ctx)
			var msg browserStreamMessage
			if err != nil || kind != websocket.MessageText || json.Unmarshal(raw, &msg) != nil {
				return
			}
			switch msg.Type {
			case "ack":
				select {
				case acks <- msg.Seq:
				default:
					return
				}
			case "pong":
				select {
				case pongs <- struct{}{}:
				default:
					return
				}
			case "input":
				select {
				case inputs <- msg:
				default:
					return
				}
			default:
				return
			}
		}
	}()
	stream, err := view.Open(ctx)
	if err != nil {
		return
	}
	defer stream.Close()
	latest := make(chan []byte, 1)
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer cancel()
		for {
			frame, err := browser.ReadViewFrame(stream)
			if err != nil {
				return
			}
			select {
			case <-latest:
			default:
			}
			select {
			case latest <- frame:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		defer cancel()
		var seq uint32
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-inputs:
				seq++
				if msg.Seq != seq || !allowed() {
					return
				}
				inputCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				err := view.Input(inputCtx, session.OwnerID, msg.Action.action(), msg.Width, msg.Height)
				stop()
				if err != nil {
					return
				}
				ack, _ := json.Marshal(map[string]any{"type": "input", "seq": seq})
				if !write(websocket.MessageText, ack) {
					return
				}
			}
		}
	}()
	// One image in flight. While the owner is decoding, the host reader
	// overwrites its single pending frame, never a FIFO of stale bitmaps.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var seq uint32
	var sent time.Time
	var frames <-chan []byte = latest
	lastPing := time.Now()
	lastPong := lastPing
	for {
		select {
		case <-ctx.Done():
			return
		case <-pongs:
			lastPong = time.Now()
		case <-tick.C:
			if time.Since(lastPong) > 12*time.Second || !allowed() || (!sent.IsZero() && time.Since(sent) > 5*time.Second) {
				return
			}
			if time.Since(lastPing) > 5*time.Second {
				if !write(websocket.MessageText, []byte(`{"type":"heartbeat"}`)) {
					return
				}
				lastPing = time.Now()
			}
		case ack := <-acks:
			if sent.IsZero() || ack != seq {
				return
			}
			sent = time.Time{}
			frames = latest
		case frame := <-frames:
			if !allowed() {
				return
			}
			seq++
			binary.BigEndian.PutUint32(frame, seq)
			if !write(websocket.MessageBinary, frame) {
				return
			}
			sent = time.Now()
			frames = nil
		}
	}
}
