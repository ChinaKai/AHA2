package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestSanitizeScratchFilenameAndSegment(t *testing.T) {
	filenameCases := []struct {
		raw  string
		want string
	}{
		{"report.zip", "report.zip"},
		{"飞书文档包.zip", "飞书文档包.zip"},
		{"../../evil.tgz", "evil.tgz"},
		{`..\..\evil.tgz`, "evil.tgz"},
		{`C:\Users\victim\secret\bundle.zip`, "bundle.zip"},
		{"dir/sub/../../", "download.bin"},
		{"dir/..", "download.bin"},
		{"..", "download.bin"},
		{".", "download.bin"},
		{"", "download.bin"},
		{"   ", "download.bin"},
		{".hidden", "hidden"},
		{"..secret.zip", "secret.zip"},
		{"...", "download.bin"},
		{"bad\x00name\r\n:*.pdf", "badname.pdf"},
		{"CON.txt", "download_CON.txt"},
		{"nul", "download_nul"},
	}
	for _, tc := range filenameCases {
		if got := SanitizeScratchFilename(tc.raw, "download.bin"); got != tc.want {
			t.Errorf("SanitizeScratchFilename(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	longUTF8 := strings.Repeat("测", 80) + ".zip"
	truncated := SanitizeScratchFilename(longUTF8, "download.bin")
	if len(truncated) > maxScratchFilenameBytes || !strings.HasSuffix(truncated, ".zip") {
		t.Fatalf("long UTF-8 filename=%q len=%d", truncated, len(truncated))
	}

	if got, ok := SanitizeScratchSegment("download-0123_abc"); !ok || got != "download-0123_abc" {
		t.Fatalf("valid segment=%q ok=%v", got, ok)
	}
	for _, bad := range []string{"", "   ", "../../..", "///"} {
		if got, ok := SanitizeScratchSegment(bad); ok {
			t.Fatalf("expected invalid segment for %q, got %q", bad, got)
		}
	}
}

func TestScratchStreamNativeLargeUnknownLengthAndRepeat(t *testing.T) {
	workDir, directory := scratchAttachmentFixture(t)
	item := domain.Workspace{Transport: "native"}
	const payloadSize = 3<<20 + 777
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(&scratchFixtureReader{}, payloadSize)); err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(hash.Sum(nil))

	source := &scratchFixtureReader{}
	result, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", io.LimitReader(source, payloadSize), ScratchStreamRequest{
		Subdirs:      []string{"browser-downloads", "dl-large-1"},
		Filename:     "bundle.zip",
		ExpectedSize: -1,
		Limit:        DefaultScratchAttachmentBytes,
	})
	if err != nil {
		t.Fatalf("materialize stream: %v", err)
	}
	wantPath := filepath.Join(directory, "browser-downloads", "dl-large-1", "bundle.zip")
	if result.Path != wantPath || result.Size != payloadSize || result.SHA256 != digest || result.MediaType != "application/zip" {
		t.Fatalf("result=%+v wantPath=%q wantSize=%d wantSHA=%q", result, wantPath, payloadSize, digest)
	}
	if source.maxRead > 32<<10 {
		t.Fatalf("max read=%d, want <= 32 KiB", source.maxRead)
	}
	if info, err := os.Stat(result.Path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("file stat=%v err=%v", info, err)
	}

	// Repeating the same download replaces the regular file atomically with no leftover partials.
	secondContent := []byte("second version of archive")
	secondDigest := attachmentDigest(string(secondContent))
	second, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", bytes.NewReader(secondContent), ScratchStreamRequest{
		Subdirs:      []string{"browser-downloads", "dl-large-1"},
		Filename:     "bundle.zip",
		ExpectedSize: int64(len(secondContent)),
		Limit:        DefaultScratchAttachmentBytes,
	})
	if err != nil || second.Path != wantPath || second.Size != int64(len(secondContent)) || second.SHA256 != secondDigest {
		t.Fatalf("repeat materialize=%+v err=%v", second, err)
	}
	readback, err := os.ReadFile(wantPath)
	if err != nil || !bytes.Equal(readback, secondContent) {
		t.Fatalf("readback=%q err=%v", readback, err)
	}
	entries, err := os.ReadDir(filepath.Dir(wantPath))
	if err != nil || len(entries) != 1 || entries[0].Name() != "bundle.zip" {
		t.Fatalf("unexpected residue in download dir: %v err=%v", entries, err)
	}
}

func TestScratchStreamRejectsOversizeInterruptedAndSymlinks(t *testing.T) {
	workDir, directory := scratchAttachmentFixture(t)
	item := domain.Workspace{Transport: "native"}

	cases := []struct {
		name     string
		source   io.Reader
		expected int64
		limit    int64
		want     error
	}{
		{"metadata oversize", strings.NewReader("ignored"), 11, 10, ErrScratchAttachmentTooLarge},
		{"unknown-length oversize", &scratchFixtureReader{}, -1, 10, ErrScratchAttachmentTooLarge},
		{"interrupted EOF", interruptedScratchReader{}, -1, 64, io.ErrUnexpectedEOF},
		{"truncated against expected", strings.NewReader("short"), 10, 64, ErrScratchAttachmentIntegrity},
		{"extra bytes beyond expected", strings.NewReader("0123456789extra"), 10, 64, ErrScratchAttachmentIntegrity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", tc.source, ScratchStreamRequest{
				Subdirs:      []string{"browser-downloads", "dl-err"},
				Filename:     "file.bin",
				ExpectedSize: tc.expected,
				Limit:        tc.limit,
			})
			if !errors.Is(err, tc.want) || result.Path != "" {
				t.Fatalf("result=%+v err=%v want=%v", result, err, tc.want)
			}
			assertEmptyScratch(t, directory)
		})
	}

	// Reject unsafe subdir/filename directly.
	if _, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", strings.NewReader("x"), ScratchStreamRequest{
		Subdirs: []string{"browser-downloads", ".."}, Filename: "ok.bin", ExpectedSize: 1, Limit: 64,
	}); !errors.Is(err, ErrScratchAttachmentDestination) {
		t.Fatalf("traversal subdir accepted: %v", err)
	}
	if _, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", strings.NewReader("x"), ScratchStreamRequest{
		Subdirs: []string{"browser-downloads", "dl-1"}, Filename: ".hidden", ExpectedSize: 1, Limit: 64,
	}); !errors.Is(err, ErrScratchAttachmentDestination) {
		t.Fatalf("hidden filename accepted: %v", err)
	}

	// Reject symlinked subdirectory inside scratch.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(directory, "browser-downloads")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("cannot create symlink: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", strings.NewReader("x"), ScratchStreamRequest{
		Subdirs: []string{"browser-downloads", "dl-sym"}, Filename: "ok.bin", ExpectedSize: 1, Limit: 64,
	}); !errors.Is(err, ErrScratchAttachmentDestination) {
		t.Fatalf("symlinked subdir accepted: %v", err)
	}
	assertEmptyScratch(t, outside)
}

func TestScratchStreamSSHUnknownSizeAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exec SSH fixture needs a POSIX shell")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("POSIX workspace materialization needs python3")
	}
	host, port := startExecSSHServer(t)
	item := agentProxyTestWorkspace(host, port)
	workDir, directory := scratchAttachmentFixture(t)

	// Interrupted stream cleans up partial and newly created subdirs.
	res, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", interruptedScratchReader{}, ScratchStreamRequest{
		Subdirs: []string{"browser-downloads", "dl-ssh-err"}, Filename: "file.bin", ExpectedSize: -1, Limit: 64,
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) || res.Path != "" {
		t.Fatalf("SSH interrupted=%+v err=%v", res, err)
	}
	assertEmptyScratch(t, directory)

	// Over-limit unknown-size stream fails and cleans up.
	res, err = MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", &scratchFixtureReader{}, ScratchStreamRequest{
		Subdirs: []string{"browser-downloads", "dl-ssh-big"}, Filename: "file.bin", ExpectedSize: -1, Limit: 16,
	})
	if !errors.Is(err, ErrScratchAttachmentTooLarge) || res.Path != "" {
		t.Fatalf("SSH oversize=%+v err=%v", res, err)
	}
	assertEmptyScratch(t, directory)

	// Cancelled context cleans up.
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	res, err = MaterializeScratchStream(cancelCtx, item, workDir, "task-1", "main", cancelAfterFirstChunk{cancel: cancel}, ScratchStreamRequest{
		Subdirs: []string{"browser-downloads", "dl-ssh-cancel"}, Filename: "file.bin", ExpectedSize: -1, Limit: 64 << 10,
	})
	if err == nil || res.Path != "" {
		t.Fatalf("SSH cancel=%+v err=%v", res, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		entries, err := os.ReadDir(directory)
		if err != nil || len(entries) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assertEmptyScratch(t, directory)

	// Stream 3 MiB unknown-length payload over SSH.
	const sshSize = 3<<20 + 513
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(&scratchFixtureReader{}, sshSize)); err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	source := &scratchFixtureReader{}
	res, err = MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", io.LimitReader(source, sshSize), ScratchStreamRequest{
		Subdirs: []string{"browser-downloads", "dl-ssh-ok"}, Filename: "archive.zip", ExpectedSize: -1, Limit: DefaultScratchAttachmentBytes,
	})
	wantPath := directory + "/browser-downloads/dl-ssh-ok/archive.zip"
	if err != nil || res.Path != wantPath || res.Size != sshSize || res.SHA256 != digest || res.MediaType != "application/zip" || source.maxRead > 32<<10 {
		t.Fatalf("SSH stream=%+v err=%v maxRead=%d", res, err, source.maxRead)
	}
	output, err := os.Open(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	hash.Reset()
	if n, err := io.Copy(hash, output); err != nil || n != sshSize || hex.EncodeToString(hash.Sum(nil)) != digest {
		t.Fatalf("SSH disk copy mismatch: n=%d err=%v", n, err)
	}
}

// tricklingReader yields one byte every 20 ms and never ends, like a device
// that keeps producing; the stream checks its deadline between reads.
type tricklingReader struct{}

func (tricklingReader) Read(p []byte) (int, error) {
	time.Sleep(20 * time.Millisecond)
	p[0] = 'x'
	return 1, nil
}

func TestScratchStreamRequestTimeoutBoundsTheTransfer(t *testing.T) {
	workDir, directory := scratchAttachmentFixture(t)
	item := domain.Workspace{Transport: "native"}
	started := time.Now()
	_, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", tricklingReader{}, ScratchStreamRequest{
		Subdirs:      []string{"hardware-files", "device_1"},
		Filename:     "slow.bin",
		ExpectedSize: -1,
		Limit:        DefaultScratchAttachmentBytes,
		Timeout:      200 * time.Millisecond,
	})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 5*time.Second {
		t.Fatalf("err=%v after %s, want the request deadline", err, time.Since(started))
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
		t.Fatalf("timed-out transfer left %v err=%v", entries, err)
	}
	// Zero keeps the default deadline: a normal transfer still succeeds.
	result, err := MaterializeScratchStream(t.Context(), item, workDir, "task-1", "main", strings.NewReader("ok"), ScratchStreamRequest{
		Subdirs: []string{"hardware-files", "device_2"}, Filename: "ok.txt", ExpectedSize: -1, Limit: 16,
	})
	if err != nil || result.Size != 2 {
		t.Fatalf("default deadline result=%+v err=%v", result, err)
	}
}
