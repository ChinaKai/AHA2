package httpapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

type hardwareWSMessage struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

type hardwareWSRead struct {
	messageType websocket.MessageType
	data        []byte
	err         error
}

func (s *Server) hardwareTerminalWebSocket(writer http.ResponseWriter, request *http.Request) {
	task, group, transport, readOnly, ok := s.hardwareTarget(writer, request)
	if !ok {
		return
	}
	if s.hardware == nil {
		writeError(writer, http.StatusServiceUnavailable, "hardware_runtime_unavailable")
		return
	}
	status := s.hardware.Status(task.ID, group.ID, transport, readOnly)
	if !status.Connected {
		writeJSON(writer, http.StatusConflict, map[string]any{
			"ok": false, "error": "hardware_not_connected", "message": "请先连接硬件终端",
		})
		return
	}
	live, unsubscribe, err := s.hardware.Subscribe(task.ID, group.ID, transport)
	if err != nil {
		writeJSON(writer, http.StatusConflict, map[string]any{
			"ok": false, "error": "hardware_subscribe_failed", "message": err.Error(),
		})
		return
	}
	defer unsubscribe()
	afterSequence := queryInt(request, "after", 0)
	if afterSequence < 0 {
		afterSequence = 0
	}
	connection, err := websocket.Accept(writer, request, &websocket.AcceptOptions{
		InsecureSkipVerify: !s.originValidationEnabled(),
		CompressionMode:    websocket.CompressionDisabled,
	})
	if err != nil {
		return
	}
	defer connection.Close(websocket.StatusNormalClosure, "")
	connection.SetReadLimit(64 * 1024)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Negotiate the cursor prefix so existing raw-byte clients stay compatible.
	// A sequence and its bytes travel in one frame, including during replay.
	sequenced := request.URL.Query().Get("cursor") == "1"
	if err := writeHardwareWSJSON(ctx, connection, map[string]any{
		"type": "ready", "status": status, "latest_sequence": afterSequence, "cursor": sequenced,
	}); err != nil {
		return
	}

	// A large replay (or a slow history flush) must not delay input or resize.
	go func() {
		defer cancel()
		s.readHardwareInput(ctx, connection, task.ID, group.ID, transport)
	}()
	output := func(sequence int64, data []byte) error {
		if sequenced {
			frame := make([]byte, 8+len(data))
			binary.BigEndian.PutUint64(frame, uint64(sequence))
			copy(frame[8:], data)
			data = frame
		}
		return writeHardwareWS(ctx, connection, websocket.MessageBinary, data)
	}

	latestSequence := afterSequence
	for ctx.Err() == nil {
		page, err := s.hardwareHistoryPage(ctx, group, transport, latestSequence, 1000)
		if err != nil {
			_ = writeHardwareWSJSON(ctx, connection, map[string]any{"type": "error", "message": "hardware_io_failed"})
			return
		}
		for _, item := range page.Items {
			if item.Direction == "rx" && item.Data != "" {
				if err := output(item.Sequence, []byte(item.Data)); err != nil {
					return
				}
			}
		}
		if page.LatestSequence <= latestSequence {
			break
		}
		latestSequence = page.LatestSequence
		if !page.HasMore {
			break
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case event, open := <-live:
			if !open {
				return
			}
			switch event.Type {
			case "output":
				if event.Sequence > 0 && event.Sequence <= latestSequence {
					continue
				}
				latestSequence = max(event.Sequence, latestSequence)
				if err := output(event.Sequence, event.Data); err != nil {
					return
				}
			case "status":
				if err := writeHardwareWSJSON(ctx, connection, map[string]any{"type": "status", "status": event.Status}); err != nil || !event.Status.Connected {
					return
				}
			}
		}
	}
}

func (s *Server) readHardwareInput(ctx context.Context, connection *websocket.Conn, taskID, hardwareID, transport string) {
	for {
		kind, data, err := connection.Read(ctx)
		if err != nil || ctx.Err() != nil {
			return
		}
		if kind == websocket.MessageBinary {
			err = s.hardware.SendRaw(taskID, hardwareID, transport, data, "websocket")
		} else {
			var control hardwareWSMessage
			if json.Unmarshal(data, &control) != nil {
				err = errors.New("invalid control message")
			} else {
				switch control.Type {
				case "input":
					err = s.hardware.SendRaw(taskID, hardwareID, transport, []byte(control.Data), "websocket")
				case "resize":
					err = s.hardware.Resize(taskID, hardwareID, transport, control.Cols, control.Rows)
				case "close":
					return
				default:
					err = errors.New("unknown control message")
				}
			}
		}
		if err != nil {
			if writeHardwareWSJSON(ctx, connection, map[string]any{"type": "error", "message": err.Error()}) != nil {
				return
			}
		}
	}
}

func writeHardwareWSJSON(ctx context.Context, connection *websocket.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeHardwareWS(ctx, connection, websocket.MessageText, data)
}

func writeHardwareWS(ctx context.Context, connection *websocket.Conn, messageType websocket.MessageType, data []byte) error {
	writeContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := connection.Write(writeContext, messageType, data)
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return err
}
