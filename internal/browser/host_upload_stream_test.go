package browser_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestHTTPHostUploadStreamAndDownloadsStatus(t *testing.T) {
	type commit struct {
		session, fence, ref string
		files               map[string][]byte
	}
	commits := make(chan commit, 2) // At most one frame per request.

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/downloads"):
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"downloads": []map[string]any{{"id": "dl-1", "filename": "done.zip", "size": 12}},
				"in_progress": []map[string]any{
					{"id": "dl-2", "filename": "saving.zip", "state": "in_progress"},
				},
				"in_progress_count": 1,
			})
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/uploads/stream"):
			receivedSession := request.Header.Get("X-AHA2-Session-Id")
			receivedFence := request.Header.Get("X-AHA2-Fence")
			receivedRef := request.Header.Get("X-AHA2-Upload-Ref")
			receivedFiles := map[string][]byte{}

			var curName string
			var curBuf bytes.Buffer
			var total int64
			for {
				var kind [1]byte
				if _, err := io.ReadFull(request.Body, kind[:]); err != nil {
					writer.WriteHeader(http.StatusRequestTimeout)
					_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{"code": "browser_upload_transfer_interrupted"}})
					return
				}
				switch kind[0] {
				case 0x01:
					var lenBuf [2]byte
					if _, err := io.ReadFull(request.Body, lenBuf[:]); err != nil {
						t.Fatal(err)
					}
					nameBuf := make([]byte, binary.BigEndian.Uint16(lenBuf[:]))
					if _, err := io.ReadFull(request.Body, nameBuf); err != nil {
						t.Fatal(err)
					}
					curName = string(nameBuf)
					curBuf.Reset()
				case 0x02:
					var lenBuf [4]byte
					if _, err := io.ReadFull(request.Body, lenBuf[:]); err != nil {
						t.Fatal(err)
					}
					chunk := make([]byte, binary.BigEndian.Uint32(lenBuf[:]))
					if _, err := io.ReadFull(request.Body, chunk); err != nil {
						t.Fatal(err)
					}
					curBuf.Write(chunk)
					total += int64(len(chunk))
				case 0x03:
					receivedFiles[curName] = append([]byte(nil), curBuf.Bytes()...)
				case 0x04:
					commits <- commit{receivedSession, receivedFence, receivedRef, receivedFiles}
					writer.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(writer).Encode(map[string]any{
						"upload": map[string]any{
							"ref":         receivedRef,
							"file_count":  len(receivedFiles),
							"total_bytes": total,
						},
					})
					return
				}
			}
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := browser.NewHTTPHost(server.URL, "tok")
	status, err := client.DownloadsStatus(context.Background(), "browser_profile_1", "sess-1")
	if err != nil {
		t.Fatalf("DownloadsStatus: %v", err)
	}
	if len(status.Downloads) != 1 || status.InProgressCount != 1 || len(status.InProgress) != 1 || status.InProgress[0].State != "in_progress" {
		t.Fatalf("unexpected status=%+v", status)
	}

	// Stream >2 MiB payload via HTTPHost.UploadStream.
	const bigSize = 3<<20 + 111
	bigPayload := bytes.Repeat([]byte("upload-chunk-"), bigSize/13+1)[:bigSize]
	res, err := client.UploadStream(
		context.Background(), "browser_profile_1", "sess-1", "tab-1",
		browser.HostUploadStreamTarget{Ref: "e1-4"},
		10<<20,
		func(_ context.Context, emit func(string, io.Reader) error) error {
			return emit("big.zip", bytes.NewReader(bigPayload))
		},
		"fence-1",
	)
	if err != nil {
		t.Fatalf("UploadStream: %v", err)
	}
	select {
	case got := <-commits:
		if got.session != "sess-1" || got.fence != "fence-1" || got.ref != "e1-4" ||
			res.FileCount != 1 || res.TotalBytes != bigSize || !bytes.Equal(got.files["big.zip"], bigPayload) {
			t.Fatalf("upload mismatch: res=%+v", res)
		}
	default:
		t.Fatal("successful upload missing its commit frame")
	}

	// Oversize stream fails with browser_upload_too_large and never sends commit frame.
	_, err = client.UploadStream(
		context.Background(), "browser_profile_1", "sess-1", "tab-1",
		browser.HostUploadStreamTarget{Ref: "e1-4"},
		1024,
		func(_ context.Context, emit func(string, io.Reader) error) error {
			return emit("huge.zip", bytes.NewReader(bytes.Repeat([]byte("x"), 2048)))
		},
		"fence-1",
	)
	// The producer can reject the stream before the HTTP handler runs.
	// Wait for every handler before ruling out a late commit.
	server.Close()
	if browser.Code(err) != "browser_upload_too_large" || len(commits) != 0 {
		t.Fatalf("oversize err=%v unexpected commits=%d", err, len(commits))
	}
}

func TestServiceActWaitMSAndContextCancellation(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	grant, tab := grantWithCaps(t, f, []string{
		domain.BrowserCapabilityOpenTab, domain.BrowserCapabilityNavigate,
		domain.BrowserCapabilitySnapshot, domain.BrowserCapabilityInteract,
	})

	// Invalid wait_ms rejected.
	if _, err := f.service.Act(ctx, "agent", grant.ID, tab.ID, browser.HostAction{Kind: "click", Ref: "e1-1", WaitMS: 5001}); browser.Code(err) != "browser_action_invalid" {
		t.Fatalf("wait_ms>5000 err=%v", err)
	}
	if _, err := f.service.Act(ctx, "agent", grant.ID, tab.ID, browser.HostAction{Kind: "click", Ref: "e1-1", WaitMS: -1}); browser.Code(err) != "browser_action_invalid" {
		t.Fatalf("wait_ms<0 err=%v", err)
	}

	// Valid wait_ms waits at least requested duration.
	start := time.Now()
	if _, err := f.service.Act(ctx, "agent", grant.ID, tab.ID, browser.HostAction{Kind: "click", Ref: "e1-1", WaitMS: 45}); err != nil {
		t.Fatalf("wait_ms=45 err=%v", err)
	}
	if elapsed := time.Since(start); elapsed < 35*time.Millisecond {
		t.Fatalf("wait_ms=45 returned too fast: %v", elapsed)
	}

	// Context cancellation interrupts wait immediately.
	cancelCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	cancelStart := time.Now()
	_, err := f.service.Act(cancelCtx, "agent", grant.ID, tab.ID, browser.HostAction{Kind: "click", Ref: "e1-1", WaitMS: 3000})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
	if elapsed := time.Since(cancelStart); elapsed > 500*time.Millisecond {
		t.Fatalf("wait did not respect context cancel: %v", elapsed)
	}
}
