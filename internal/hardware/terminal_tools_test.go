package hardware

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestANSIStripperRemovesControlSequencesAcrossRecords(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"\x1b[01;32mroot@board\x1b[00m:~# ":       "root@board:~# ",
		"\x1b]3008;start=1;user=root\x1b\\ok\r\n": "ok\r\n",
		"\x1b]0;title\x07text\tcol\n":             "text\tcol\n",
		"\x1b[?2004hprompt\x1b[?2004l\r":          "prompt\r",
		"\x1b(Bplain\x1b=\x1b>":                   "plain",
		"bell\x07 kept":                           "bell kept",
		"中文\x1b[K输出":                              "中文输出",
	}
	for input, want := range cases {
		if got := StripANSI(input); got != want {
			t.Fatalf("StripANSI(%q)=%q want %q", input, got, want)
		}
	}
	// A sequence split across two records is still removed as a whole.
	var stripper ANSIStripper
	got := stripper.Feed("a\x1b[3") + stripper.Feed("1mred\x1b]0;ti") + stripper.Feed("tle\x1b") + stripper.Feed("\\b")
	if got != "aredb" {
		t.Fatalf("split sequences=%q", got)
	}
}

// feedPrompt runs one secretStream over the chunks with the given gate.
func feedPrompt(secret string, allowed func() bool, chunks ...string) (string, bool) {
	filter := newSecretStream(secret)
	filter.promptAllowed = allowed
	var output []byte
	exempted := false
	for _, chunk := range chunks {
		output = append(output, filter.Feed([]byte(chunk))...)
		exempted = filter.takeExempted() || exempted
	}
	output = append(output, filter.Finish()...)
	return string(output), exempted
}

func TestPromptReleaseIsLimitedToAuthenticatedPromptShapes(t *testing.T) {
	t.Parallel()
	allow := func() bool { return true }
	mask := secretMaskFor("root")
	released := map[string]string{
		"root@board:~# ":                               "root@board:~# ",
		"\r\nroot@board:/tmp# ":                        "\r\nroot@board:/tmp# ",
		"[root@board ~]# ":                             "[root@board ~]# ",
		"\x1b[?2004h\x1b[01;32mroot@board\x1b[00m:~# ": "\x1b[?2004h\x1b[01;32mroot@board\x1b[00m:~# ",
		"ls\r\nroot@rootbox:~# ":                       "ls\r\nroot@" + mask + "box:~# ",
	}
	for input, want := range released {
		got, exempted := feedPrompt("root", allow, input)
		if got != want || !exempted {
			t.Fatalf("prompt %q => %q exempted=%v, want %q", input, got, exempted, want)
		}
	}
	// Byte-by-byte delivery must reach the same decision.
	chunks := strings.Split("root@board:~# ", "")
	if got, exempted := feedPrompt("root", allow, chunks...); got != "root@board:~# " || !exempted {
		t.Fatalf("one-byte prompt=%q exempted=%v", got, exempted)
	}
	masked := map[string]string{
		"root\r\n":                mask + "\r\n",           // standalone credential
		"echo root\r\n":           "echo " + mask + "\r\n", // not at a line start
		"user is root@board: x":   "user is " + mask + "@board: x",
		"root@\r\n":               mask + "@\r\n",          // no host
		"root@board/x":            mask + "@board/x",       // wrong terminator
		"rootroot@board:":         mask + mask + "@board:", // second match not at boundary
		"root:x:0:0:root:/root:":  mask + ":x:0:0:" + mask + ":/" + mask + ":",
		"\x1b]0;root@board:~\x07": "\x1b]0;" + mask + "@board:~\x07", // inside a title sequence
	}
	for input, want := range masked {
		got, exempted := feedPrompt("root", allow, input)
		if got != want || exempted {
			t.Fatalf("non-prompt %q => %q exempted=%v, want %q", input, got, exempted, want)
		}
	}
	// A prompt still undecided at EOF is masked.
	if got, _ := feedPrompt("root", allow, "root@boa"); got != mask+"@boa" {
		t.Fatalf("EOF prompt=%q", got)
	}
	// A host that never ends is masked after the host limit.
	long := "root@" + strings.Repeat("h", promptHostLimit+1) + ":"
	if got, _ := feedPrompt("root", allow, long); got != mask+long[len("root"):] {
		t.Fatalf("long host=%q", got)
	}
	// Login windows (gate closed) and sessions without the gate mask everything.
	if got, exempted := feedPrompt("root", func() bool { return false }, "root@board:~# "); got != mask+"@board:~# " || exempted {
		t.Fatalf("closed gate=%q", got)
	}
	if got, _ := feedPrompt("root", nil, "root@board:~# "); got != mask+"@board:~# " {
		t.Fatalf("no gate=%q", got)
	}
}

// newPromptFixture connects a raw TCP device whose username equals its
// password and returns the fake peer.
func newPromptFixture(t *testing.T, username, password string) (*Manager, *memoryRecorder, net.Conn) {
	t.Helper()
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	client, peer := net.Pipe()
	manager.dialNetwork = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	t.Cleanup(func() { _ = manager.Close(); _ = peer.Close() })
	go func() { _, _ = io.Copy(io.Discard, peer) }()
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeNetwork, Username: username, Access: domain.HardwareAccessReadWrite,
		Network: domain.HardwareNetworkConfig{Host: "127.0.0.1", Port: 2323, Protocol: domain.HardwareProtocolRaw},
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{TaskID: "task", HardwareID: "board", Transport: "network", Group: group, Password: password}); err != nil {
		t.Fatal(err)
	}
	return manager, recorder, peer
}

func recordedText(recorder *memoryRecorder, direction string) (string, []domain.HardwareIOEvent) {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	var text strings.Builder
	var items []domain.HardwareIOEvent
	for _, item := range recorder.events {
		if item.Direction == direction {
			text.WriteString(item.Data)
			items = append(items, item)
		}
	}
	return text.String(), append([]domain.HardwareIOEvent(nil), items...)
}

func waitRecorded(t *testing.T, recorder *memoryRecorder, direction, marker string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if text, _ := recordedText(recorder, direction); strings.Contains(text, marker) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	text, _ := recordedText(recorder, direction)
	t.Fatalf("%s never contained %q: %q", direction, marker, text)
}

func TestSessionReleasesOnlyAuthenticatedShellPromptWhenUsernameEqualsPassword(t *testing.T) {
	t.Parallel()
	manager, recorder, peer := newPromptFixture(t, "root", "root")
	mask := secretMaskFor("root")
	// Login window: a prompt-shaped line while the login is armed stays masked.
	_, _ = peer.Write([]byte("root@board: banner\r\nboard login: "))
	waitRecorded(t, recorder, "tx", mask+"\\r\\n")
	_, _ = peer.Write([]byte("root\r\nPassword: "))
	waitRecorded(t, recorder, "tx", "<password>")
	// The first shell prompt authenticates and is released in the same read.
	_, _ = peer.Write([]byte("\r\nroot@board:~# "))
	waitForHardwareLoginStatusAt(t, manager, "task", "board", "network", "authenticated")
	waitRecorded(t, recorder, "rx", "root@board:~# ")
	_, _ = peer.Write([]byte("echo root\r\nroot\r\nroot@board:~# "))
	waitRecorded(t, recorder, "rx", "echo "+mask+"\r\n"+mask+"\r\nroot@board:~# ")

	rx, items := recordedText(recorder, "rx")
	if !strings.Contains(rx, mask+"@board: banner") || !strings.Contains(rx, mask+"\r\nPassword: ") {
		t.Fatalf("login window leaked the credential: %q", rx)
	}
	if strings.Count(rx, "root") != strings.Count(rx, "root@board:~# ") {
		t.Fatalf("credential released outside prompts: %q", rx)
	}
	marked := 0
	for _, item := range items {
		if item.Source == sourcePromptReleased {
			marked++
		}
	}
	if marked == 0 {
		t.Fatal("released prompt rows were not marked for history replay")
	}
	tx, _ := recordedText(recorder, "tx")
	if strings.Contains(tx, "root") {
		t.Fatalf("tx records leaked the credential: %q", tx)
	}

	// History replay keeps marked rows and still masks every other row.
	page := RedactHistory(domain.HardwareIOPage{Items: append(items, domain.HardwareIOEvent{
		Sequence: 999, Transport: "network", Direction: "rx", Data: "legacy root@board:~# root\n", Source: "runtime",
	})}, "root")
	replayed := ""
	for _, item := range page.Items {
		replayed += item.Data
	}
	if !strings.Contains(replayed, "root@board:~# ") || strings.Contains(replayed, "legacy root") || strings.Contains(replayed, "# root\n") {
		t.Fatalf("history replay=%q", replayed)
	}
	if PublicIOSource(sourcePromptReleased) != "runtime" {
		t.Fatal("internal marker leaks as a public source")
	}
}

func TestSessionWithDifferentPasswordNeverReleasesIt(t *testing.T) {
	t.Parallel()
	manager, recorder, peer := newPromptFixture(t, "admin", "s3cret")
	_, _ = peer.Write([]byte("login: "))
	waitRecorded(t, recorder, "tx", "admin")
	_, _ = peer.Write([]byte("Password: "))
	waitRecorded(t, recorder, "tx", "<password>")
	_, _ = peer.Write([]byte("\r\nadmin@board:~# "))
	waitForHardwareLoginStatusAt(t, manager, "task", "board", "network", "authenticated")
	_, _ = peer.Write([]byte("s3cret\r\ns3cret@board:~# "))
	waitRecorded(t, recorder, "rx", "@board:~# ")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rx, _ := recordedText(recorder, "rx")
		if strings.Count(rx, "@board:~# ") == 2 {
			if strings.Contains(rx, "s3cret") {
				t.Fatalf("password released: %q", rx)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("second prompt never recorded")
}

type fakeSSHRunner struct {
	stdout, stderr string
	exit           int
	block          bool
	calls          atomic.Int32
	closed         atomic.Bool
}

func (runner *fakeSSHRunner) RunCommand(ctx context.Context, command string, stdout, stderr io.Writer) (int, error) {
	runner.calls.Add(1)
	if runner.block {
		<-ctx.Done()
		return -1, ctx.Err()
	}
	_, _ = io.WriteString(stdout, runner.stdout+command)
	_, _ = io.WriteString(stderr, runner.stderr)
	return runner.exit, nil
}

func (runner *fakeSSHRunner) Close() error { runner.closed.Store(true); return nil }

func TestRunSSHCommandDialsShortLivedClientAndRedactsErrors(t *testing.T) {
	t.Parallel()
	manager := NewManager(nil)
	runner := &fakeSSHRunner{stdout: "out:", stderr: "warn", exit: 3}
	var dialed atomic.Int32
	manager.dialSSHCommand = func(_ context.Context, endpoint, username, password, _ string) (sshCommandRunner, io.Closer, error) {
		dialed.Add(1)
		if endpoint != "192.0.2.9:22" || username != "root" || password != "pw-secret" {
			return nil, nil, errors.New("unexpected dial target")
		}
		return runner, runner, nil
	}
	group := domain.HardwareGroup{ID: "srv", Mode: domain.HardwareModeNetwork, Username: "root", Access: domain.HardwareAccessReadOnly,
		Network: domain.HardwareNetworkConfig{Host: "192.0.2.9", Port: 22, Protocol: domain.HardwareProtocolSSH}}
	request := ConnectRequest{TaskID: "task", HardwareID: "srv", Transport: "network", Group: group, Password: "pw-secret"}
	var stdout, stderr bytes.Buffer
	code, err := manager.RunSSHCommand(context.Background(), request, "uname -a", &stdout, &stderr)
	if err != nil || code != 3 || stdout.String() != "out:uname -a" || stderr.String() != "warn" || dialed.Load() != 1 || !runner.closed.Load() {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q dialed=%d", code, err, stdout.String(), stderr.String(), dialed.Load())
	}
	manager.dialSSHCommand = func(context.Context, string, string, string, string) (sshCommandRunner, io.Closer, error) {
		return nil, nil, errors.New("auth failed for pw-secret")
	}
	if _, err := manager.RunSSHCommand(context.Background(), request, "id", io.Discard, io.Discard); err == nil || strings.Contains(err.Error(), "pw-secret") {
		t.Fatalf("dial error=%v", err)
	}
	group.Network.Protocol = domain.HardwareProtocolTelnet
	request.Group = group
	if _, err := manager.RunSSHCommand(context.Background(), request, "id", io.Discard, io.Discard); !errors.Is(err, ErrSSHCommandUnavailable) {
		t.Fatalf("telnet err=%v", err)
	}
}

func TestStreamADBCopiesStdoutAndStopsOnWriterError(t *testing.T) {
	executable, logPath := fakeADB(t, `if [ "$1" = "connect" ]; then echo "connected to $2"; exit 0; fi
if [ "$1" = "-s" ] && [ "$3" = "get-state" ]; then echo device; exit 0; fi
if [ "$1" = "-s" ] && [ "$2" = "192.0.2.44:5555" ] && [ "$3" = "exec-out" ]; then
  printf '\211PNG\r\n\032\n'; head -c 200000 /dev/zero; printf 'warn' >&2; exit 0
fi`)
	var output bytes.Buffer
	result, err := streamADBWithExecutable(context.Background(), executable, ADBStreamTCP, "192.0.2.44:5555", []string{"exec-out", "screencap", "-p"}, &output, 5*time.Second)
	if err != nil || result.ExitCode != 0 || output.Len() != 8+200000 || !bytes.HasPrefix(output.Bytes(), []byte("\x89PNG")) || string(result.Stderr) != "warn" {
		t.Fatalf("result=%#v err=%v bytes=%d", result, err, output.Len())
	}
	assertNoHostADBCommands(t, adbCalls(t, logPath), "mdns", "pair", "kill-server")
	limit := &failingWriter{limit: 1024}
	if _, err := streamADBWithExecutable(context.Background(), executable, ADBStreamTCP, "192.0.2.44:5555", []string{"exec-out", "screencap", "-p"}, limit, 5*time.Second); !errors.Is(err, errWriterFull) {
		t.Fatalf("writer error was not returned: %v", err)
	}
}

var errWriterFull = errors.New("writer full")

type failingWriter struct {
	limit int
	count int
}

func (writer *failingWriter) Write(data []byte) (int, error) {
	if writer.count+len(data) > writer.limit {
		return 0, errWriterFull
	}
	writer.count += len(data)
	return len(data), nil
}

// A page's first segment ends at the first released prompt record: the
// continuation guard is computed from that segment alone, exactly like the
// replay filter that restarts after the released record. A lone "o" that may
// continue an earlier page's "r" stays masked even when more output follows
// the released record.
func TestRedactHistoryContinuationUsesOnlyTheFirstSegment(t *testing.T) {
	t.Parallel()
	page := RedactHistory(domain.HardwareIOPage{Items: []domain.HardwareIOEvent{
		{Sequence: 1, Transport: "network", Direction: "rx", Data: "o", Source: "runtime"},
		{Sequence: 2, Transport: "network", Direction: "rx", Data: "root@board:~# ", Source: sourcePromptReleased},
		{Sequence: 3, Transport: "network", Direction: "rx", Data: "x", Source: "runtime"},
	}}, "root")
	if page.Items[0].Data == "o" {
		t.Fatalf("first-segment fragment was released: %q", page.Items[0].Data)
	}
	if page.Items[1].Data != "root@board:~# " || page.Items[2].Data != "x" {
		t.Fatalf("released prompt or later output changed: %q %q", page.Items[1].Data, page.Items[2].Data)
	}
}
