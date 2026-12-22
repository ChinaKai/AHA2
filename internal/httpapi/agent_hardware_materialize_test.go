package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
	"github.com/ChinaKai/AHA2/internal/workspace"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// fakeDeviceFiles answers the materialize ADB/SSH command shapes from an
// in-memory file table, parsing the single-quoted path the way a POSIX
// shell would.
type fakeDeviceFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	calls []string
}

var quotedPathPattern = regexp.MustCompile(`^'((?:[^']|'\\'')*)'`)

func unquoteShellPath(text string) (string, string, bool) {
	match := quotedPathPattern.FindStringSubmatch(text)
	if match == nil {
		return "", "", false
	}
	return strings.ReplaceAll(match[1], `'\''`, `'`), text[len(match[0]):], true
}

// run executes a size check ("test -f P && test -r P && wc -c < P") or a
// "cat P"; ok is false for unknown command shapes.
func (d *fakeDeviceFiles) run(command string, stdout io.Writer) (int, bool) {
	d.mu.Lock()
	d.calls = append(d.calls, command)
	d.mu.Unlock()
	if rest, found := strings.CutPrefix(command, "test -f "); found {
		path, _, ok := unquoteShellPath(rest)
		if !ok {
			return 2, true
		}
		d.mu.Lock()
		content, exists := d.files[path]
		d.mu.Unlock()
		if !exists {
			return 1, true
		}
		_, _ = fmt.Fprintf(stdout, "%d\n", len(content))
		return 0, true
	}
	if rest, found := strings.CutPrefix(command, "cat "); found {
		path, tail, ok := unquoteShellPath(rest)
		if !ok || tail != "" {
			return 2, true
		}
		d.mu.Lock()
		content, exists := d.files[path]
		d.mu.Unlock()
		if !exists {
			return 1, true
		}
		_, _ = stdout.Write(content)
		return 0, true
	}
	return 0, false
}

func (d *fakeDeviceFiles) lastCall() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) == 0 {
		return ""
	}
	return d.calls[len(d.calls)-1]
}

type materializeFixture struct {
	*hardwareAuthorizationFixture
	api     *httptest.Server
	device  *fakeDeviceFiles
	adbArgs chan []string
	scratch string
}

var materializePNG = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 600)...)

func newMaterializeFixture(t *testing.T, limit int64) *materializeFixture {
	t.Helper()
	base := newHardwareAuthorizationFixture(t, false)
	f := &materializeFixture{hardwareAuthorizationFixture: base, device: &fakeDeviceFiles{files: map[string][]byte{}}, adbArgs: make(chan []string, 64)}
	bound, err := base.h.database.Workspace(base.h.ctx, base.task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	workDir := base.task.TaskWorkspacePath
	if workDir == "" {
		workDir = bound.RootPath
	}
	if f.scratch, err = workspace.EnsureScratchDir(base.h.ctx, bound, workDir, base.task.ID, "main"); err != nil {
		t.Fatal(err)
	}
	stream := func(ctx context.Context, connection, target string, args []string, stdout io.Writer, timeout time.Duration) (hardware.ADBExecResult, error) {
		if connection != hardware.ADBStreamWireless || target != "192.0.2.24:5555" {
			return hardware.ADBExecResult{}, fmt.Errorf("unexpected target %s %s", connection, target)
		}
		f.adbArgs <- append([]string(nil), args...)
		switch {
		case len(args) == 2 && (args[0] == "shell" || args[0] == "exec-out"):
			if code, ok := f.device.run(args[1], stdout); ok {
				return hardware.ADBExecResult{ExitCode: code}, nil
			}
		}
		switch strings.Join(args, " ") {
		case "exec-out screencap -p":
			_, err := stdout.Write(materializePNG)
			return hardware.ADBExecResult{Stderr: []byte("warn")}, err
		case "exec-out flood":
			chunk := make([]byte, 1024)
			for {
				if _, err := stdout.Write(chunk); err != nil {
					return hardware.ADBExecResult{}, err
				}
			}
		case "exec-out hang":
			<-ctx.Done()
			return hardware.ADBExecResult{}, hardware.ErrADBStreamTimeout
		case "shell false":
			return hardware.ADBExecResult{ExitCode: 1, Stderr: []byte("nope")}, nil
		}
		return hardware.ADBExecResult{}, fmt.Errorf("unexpected args %q", args)
	}
	secrets := &fakeSecretStore{values: map[string]string{"fixture/login": base.secret, "fixture/ssh": "ssh-" + base.secret}}
	f.api = httptest.NewServer(New(Config{Store: base.h.database, App: base.h.service, Auth: auth.NewService(base.h.database, "setup-test", time.Hour), AgentCapabilities: base.h.caps, Hardware: base.manager, Secrets: secrets, StreamADB: stream, ScratchAttachmentLimit: limit}).Handler())
	t.Cleanup(f.api.Close)
	return f
}

func (f *materializeFixture) materialize(t *testing.T, args map[string]any) coreMCPToolCall {
	t.Helper()
	return coreMCPCallTool(t, f.api.URL+"/api/v1/agent/hardware/mcp", f.token, "hardware_file_materialize", args)
}

func (f *materializeFixture) setADBAccess(t *testing.T, access string) {
	t.Helper()
	resource := f.adb
	resource.Access = access
	resource.UpdatedAt = time.Now().UTC()
	if err := f.h.database.UpsertHardwareResource(f.h.ctx, resource); err != nil {
		t.Fatal(err)
	}
}

func assertScratchFile(t *testing.T, payload map[string]any, want []byte) string {
	t.Helper()
	path, _ := payload["path"].(string)
	if path == "" || !filepath.IsAbs(path) {
		t.Fatalf("path=%v", payload)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(want)
	if string(got) != string(want) || payload["sha256"] != hex.EncodeToString(sum[:]) || payload["size"] != float64(len(want)) {
		t.Fatalf("scratch file mismatch: size=%v sha=%v got=%d bytes", payload["size"], payload["sha256"], len(got))
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("scratch file mode=%v err=%v", info.Mode(), err)
	}
	return path
}

// scratchTree lists every entry below directory as slash paths.
func scratchTree(t *testing.T, directory string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(directory, func(current string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if current != directory {
			relative, _ := filepath.Rel(directory, current)
			names = append(names, filepath.ToSlash(relative))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// hardwareFileDir is the per-call directory
// scratch/<agent>/hardware-files/<hardware-id>_<random>/.
var hardwareFileDir = regexp.MustCompile(`^hardware-files/([a-z0-9_-]+)_[0-9a-f]{20}$`)

func TestHardwareFileMaterializeADBPullAndExecIntoScratch(t *testing.T) {
	f := newMaterializeFixture(t, 4096)
	content := []byte("hello device\nline two\n")
	f.device.files["/sdcard/logs/app log.txt"] = content
	pulled := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_pull", "remote_path": "/sdcard/logs/app log.txt"}))
	path := assertScratchFile(t, pulled, content)
	if pulled["filename"] != "app log.txt" || filepath.Base(path) != "app log.txt" || pulled["media_type"] != "text/plain" || pulled["source"] != "adb_pull" {
		t.Fatalf("pull=%v", pulled)
	}
	if want := "cat '/sdcard/logs/app log.txt'"; f.device.lastCall() != want {
		t.Fatalf("last device command=%q want %q", f.device.lastCall(), want)
	}
	raw, _ := os.ReadFile(path)
	text := fmt.Sprint(pulled)
	if strings.Contains(text, "hello device") || strings.Contains(text, "192.0.2.24") || strings.Contains(text, "5555") || strings.Contains(text, string(raw)) {
		t.Fatalf("result leaked content or target: %v", pulled)
	}
	relative, err := filepath.Rel(f.scratch, filepath.Dir(path))
	if match := hardwareFileDir.FindStringSubmatch(filepath.ToSlash(relative)); err != nil || match == nil || match[1] != "device" {
		t.Fatalf("file %s is not in a hardware-files call directory of %s", path, f.scratch)
	}

	// A second pull of the same name never overwrites.
	f.device.files["/sdcard/logs/app log.txt"] = []byte("second")
	again := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_pull", "remote_path": "/sdcard/logs/app log.txt"}))
	secondPath := assertScratchFile(t, again, []byte("second"))
	if again["filename"] != "app log.txt" || filepath.Dir(secondPath) == filepath.Dir(path) {
		t.Fatalf("second pull=%v shares the first call directory", again)
	}
	if raw, _ := os.ReadFile(path); string(raw) != string(content) {
		t.Fatal("first file was overwritten")
	}

	// Shell metacharacters in the path stay one quoted argument.
	hostile := "/sdcard/a'; touch /pwned; echo '$(id)`x`"
	f.device.files[hostile] = []byte("quoted")
	quoted := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_pull", "remote_path": hostile, "filename": "quoted.bin"}))
	assertScratchFile(t, quoted, []byte("quoted"))
	if want := "cat " + hardware.ShellQuote(hostile); f.device.lastCall() != want || !strings.HasPrefix(want, "cat '/sdcard/a'\\''") {
		t.Fatalf("hostile command=%q", f.device.lastCall())
	}

	// adb_exec streams raw stdout with a content-sniffed type.
	shot := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_exec", "args": []string{"exec-out", "screencap", "-p"}}))
	assertScratchFile(t, shot, materializePNG)
	if shot["media_type"] != "image/png" || !strings.HasSuffix(shot["filename"].(string), ".png") || !strings.HasPrefix(shot["filename"].(string), "device-adb-") || shot["exit_code"] != float64(0) || shot["stderr"] != "warn" {
		t.Fatalf("screencap=%v", shot)
	}
	failed := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_exec", "args": []string{"shell", "false"}, "filename": "false.txt"}))
	if failed["exit_code"] != float64(1) || failed["stderr"] != "nope" || failed["size"] != float64(0) {
		t.Fatalf("non-zero adb_exec=%v", failed)
	}

	// The plain HTTP route takes hardware_id from the path.
	response := agentRequest(t, f.api.URL+"/api/v1/agent/hardware/device/materialize", http.MethodPost, f.token, map[string]any{"source": "adb_pull", "remote_path": "/sdcard/logs/app log.txt", "filename": "http.txt"})
	var body map[string]any
	decodeResponse(t, response, &body)
	if response.StatusCode != http.StatusOK || body["filename"] != "http.txt" {
		t.Fatalf("HTTP status=%d body=%v", response.StatusCode, body)
	}
	assertScratchFile(t, body, []byte("second"))
	response = agentRequest(t, f.api.URL+"/api/v1/agent/hardware/device/materialize", http.MethodPost, f.token, map[string]any{"hardware_id": "board", "source": "adb_pull", "remote_path": "/x"})
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("hardware_id in body status=%d", response.StatusCode)
	}
}

func TestHardwareFileMaterializeRejectsUnsafeInputsAndOversizeWithoutLeftovers(t *testing.T) {
	f := newMaterializeFixture(t, 1024)
	f.device.files["/data/small.txt"] = []byte("ok")
	f.device.files["/data/big.bin"] = make([]byte, 2048)
	first := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_pull", "remote_path": "/data/small.txt"}))
	assertScratchFile(t, first, []byte("ok"))
	scratchDir := f.scratch

	for _, tc := range []struct {
		name string
		args map[string]any
		code string
	}{
		{"traversal filename", map[string]any{"source": "adb_pull", "remote_path": "/data/small.txt", "filename": "../escape.txt"}, "invalid_arguments"},
		{"slash filename", map[string]any{"source": "adb_pull", "remote_path": "/data/small.txt", "filename": "a/b.txt"}, "invalid_arguments"},
		{"dot dot filename", map[string]any{"source": "adb_pull", "remote_path": "/data/small.txt", "filename": ".."}, "invalid_arguments"},
		{"relative remote", map[string]any{"source": "adb_pull", "remote_path": "data/small.txt"}, "invalid_arguments"},
		{"newline remote", map[string]any{"source": "adb_pull", "remote_path": "/data/x\nrm"}, "invalid_arguments"},
		{"args on pull", map[string]any{"source": "adb_pull", "remote_path": "/data/small.txt", "args": []string{"shell", "id"}}, "invalid_arguments"},
		{"remote_path on exec", map[string]any{"source": "adb_exec", "remote_path": "/data/small.txt", "args": []string{"shell", "id"}}, "invalid_arguments"},
		{"unknown source", map[string]any{"source": "http_get", "remote_path": "/data/small.txt"}, "invalid_arguments"},
		{"timeout bound", map[string]any{"source": "adb_pull", "remote_path": "/data/small.txt", "timeout_seconds": 601}, "invalid_arguments"},
		{"host command", map[string]any{"source": "adb_exec", "args": []string{"connect", "203.0.113.9:5555"}}, "adb_command_not_allowed"},
		{"forward", map[string]any{"source": "adb_exec", "args": []string{"forward", "tcp:1", "tcp:2"}}, "adb_command_not_allowed"},
		{"other serial", map[string]any{"source": "adb_exec", "args": []string{"-s", "other:5555", "shell", "id"}}, "adb_command_not_allowed"},
		{"missing file", map[string]any{"source": "adb_pull", "remote_path": "/data/missing"}, "hardware_remote_file_invalid"},
		{"declared too large", map[string]any{"source": "adb_pull", "remote_path": "/data/big.bin"}, "hardware_file_too_large"},
		{"streamed too large", map[string]any{"source": "adb_exec", "args": []string{"exec-out", "flood"}, "filename": "flood.bin"}, "hardware_file_too_large"},
		{"timeout", map[string]any{"source": "adb_exec", "args": []string{"exec-out", "hang"}, "filename": "hang.bin", "timeout_seconds": 1}, "hardware_timeout"},
		{"ssh_pull on adb", map[string]any{"source": "ssh_pull", "remote_path": "/data/small.txt"}, "hardware_materialize_unavailable"},
		{"unbound hardware", map[string]any{"hardware_id": "ghost", "source": "adb_pull", "remote_path": "/data/small.txt"}, "hardware_group_not_found"},
		{"serial transport", map[string]any{"hardware_id": "board", "source": "adb_pull", "remote_path": "/data/small.txt"}, "hardware_materialize_unavailable"},
	} {
		if _, ok := tc.args["hardware_id"]; !ok {
			tc.args["hardware_id"] = "device"
		}
		result := f.materialize(t, tc.args)
		if !result.IsError || !strings.Contains(result.Text, tc.code) {
			t.Fatalf("%s: want %s, got %#v", tc.name, tc.code, result)
		}
		// The declared size is checked before any byte is transferred.
		if tc.name == "declared too large" && !strings.HasPrefix(f.device.lastCall(), "test -f ") {
			t.Fatalf("oversize file was transferred: last command %q", f.device.lastCall())
		}
	}
	names := scratchTree(t, scratchDir)
	if len(names) != 3 || names[0] != "hardware-files" || !hardwareFileDir.MatchString(names[1]) || names[2] != names[1]+"/small.txt" {
		t.Fatalf("scratch kept partial files or directories of rejected calls: %v", names)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(scratchDir), "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("traversal wrote outside scratch: %v", err)
	}
}

func TestHardwareFileMaterializePullsOnReadOnlyButExecNeedsWrite(t *testing.T) {
	f := newMaterializeFixture(t, 4096)
	f.device.files["/data/log.txt"] = []byte("read only ok")
	f.setADBAccess(t, domain.HardwareAccessReadOnly)
	pulled := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_pull", "remote_path": "/data/log.txt"}))
	assertScratchFile(t, pulled, []byte("read only ok"))
	result := f.materialize(t, map[string]any{"hardware_id": "device", "source": "adb_exec", "args": []string{"exec-out", "screencap", "-p"}})
	// Like the other hardware writes, the denial is HTTP 403 on MCP too.
	if result.Status != http.StatusForbidden {
		t.Fatalf("read-only adb_exec=%#v", result)
	}
	response := agentRequest(t, f.api.URL+"/api/v1/agent/hardware/device/materialize", http.MethodPost, f.token, map[string]any{"source": "adb_exec", "args": []string{"exec-out", "screencap", "-p"}})
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("HTTP read-only adb_exec status=%d", response.StatusCode)
	}
	select {
	case args := <-drainLast(f.adbArgs):
		if strings.Join(args, " ") == "exec-out screencap -p" {
			t.Fatal("read-only adb_exec reached the device")
		}
	default:
	}
}

// drainLast returns a channel holding only the most recent queued value.
func drainLast(source chan []string) chan []string {
	last := make(chan []string, 1)
	for {
		select {
		case value := <-source:
			select {
			case <-last:
			default:
			}
			last <- value
		default:
			return last
		}
	}
}

// serveMaterializeSSH is an SSH server whose exec channels run the fake
// device file table; "fail" exits 7 with stderr.
func serveMaterializeSSH(t *testing.T, device *fakeDeviceFiles, password string) (string, int) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(metadata ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) {
		if metadata.User() == "root" && string(given) == password {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				server, channels, requests, err := ssh.NewServerConn(connection, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for request := range channels {
					channel, channelRequests, err := request.Accept()
					if err != nil {
						return
					}
					go func() {
						for channelRequest := range channelRequests {
							if channelRequest.Type != "exec" {
								_ = channelRequest.Reply(false, nil)
								continue
							}
							length := binary.BigEndian.Uint32(channelRequest.Payload)
							command := string(channelRequest.Payload[4 : 4+length])
							_ = channelRequest.Reply(true, nil)
							// Workspace cleanup sends its script over stdin. Read it before
							// acknowledging completion so the client cannot race an early EOF.
							if command == "sh -s" {
								if _, err := io.Copy(io.Discard, channel); err != nil {
									_ = channel.Close()
									return
								}
							}
							status := 0
							if command == "fail" {
								_, _ = channel.Stderr().Write([]byte("boom"))
								status = 7
							} else if code, ok := device.run(command, channel); ok {
								status = code
							} else {
								_, _ = channel.Write([]byte("ran:" + command))
							}
							_, _ = channel.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, uint32(status)))
							_ = channel.Close()
						}
					}()
				}
			}()
		}
	}()
	home := t.TempDir()
	directory := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	known, _ := ssh.NewPublicKey(publicKey)
	if err := os.WriteFile(filepath.Join(directory, "known_hosts"), []byte(knownhosts.Line([]string{listener.Addr().String()}, known)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	_, portText, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	return "127.0.0.1", port
}

func TestHardwareSSHPullAndExecUseStoredCredentialOverExecChannels(t *testing.T) {
	f := newMaterializeFixture(t, 4096)
	host, port := serveMaterializeSSH(t, f.device, "ssh-"+f.secret)
	now := time.Now().UTC()
	router := domain.HardwareResource{ID: domain.NewID("resource"), Description: "SSH fixture", Mode: domain.HardwareModeNetwork, Network: domain.HardwareNetworkConfig{Host: host, Port: port, Protocol: domain.HardwareProtocolSSH, SSHAuth: domain.HardwareSSHAuthPassword}, Username: "root", CredentialRef: "fixture/ssh", PasswordConfigured: true, Access: domain.HardwareAccessReadOnly, CreatedAt: now, UpdatedAt: now}
	if err := f.h.database.UpsertHardwareResource(f.h.ctx, router); err != nil {
		t.Fatal(err)
	}
	if err := f.h.database.ReplaceTaskHardwareBindings(f.h.ctx, f.task.ID, []domain.TaskHardwareBinding{{TaskID: f.task.ID, ID: "board", ResourceID: f.board.ID}, {TaskID: f.task.ID, ID: "device", ResourceID: f.adb.ID}, {TaskID: f.task.ID, ID: "router", ResourceID: router.ID}}); err != nil {
		t.Fatal(err)
	}
	f.device.files["/etc/os-release"] = []byte("NAME=Fixture\n")
	pulled := decodeToolJSON(t, f.materialize(t, map[string]any{"hardware_id": "router", "source": "ssh_pull", "remote_path": "/etc/os-release"}))
	assertScratchFile(t, pulled, []byte("NAME=Fixture\n"))
	if pulled["filename"] != "os-release" || pulled["source"] != "ssh_pull" {
		t.Fatalf("ssh_pull=%v", pulled)
	}
	if want := "cat '/etc/os-release'"; f.device.lastCall() != want {
		t.Fatalf("ssh command=%q", f.device.lastCall())
	}
	if text := fmt.Sprint(pulled); strings.Contains(text, f.secret) || strings.Contains(text, strconv.Itoa(port)) || strings.Contains(text, "root") {
		t.Fatalf("ssh_pull leaked target or credential: %v", pulled)
	}
	for _, tc := range []struct {
		args map[string]any
		code string
	}{
		{map[string]any{"source": "ssh_pull", "remote_path": "/etc/missing"}, "hardware_remote_file_invalid"},
		{map[string]any{"source": "adb_pull", "remote_path": "/etc/os-release"}, "hardware_materialize_unavailable"},
	} {
		tc.args["hardware_id"] = "router"
		if result := f.materialize(t, tc.args); !result.IsError || !strings.Contains(result.Text, tc.code) {
			t.Fatalf("want %s, got %#v", tc.code, result)
		}
	}
	f.device.files["/var/huge.log"] = make([]byte, 8192)
	if result := f.materialize(t, map[string]any{"hardware_id": "router", "source": "ssh_pull", "remote_path": "/var/huge.log"}); !result.IsError || !strings.Contains(result.Text, "hardware_file_too_large") {
		t.Fatalf("ssh too large=%#v", result)
	}

	// hardware_exec over SSH reports the real exit status and is refused on
	// read-only hardware.
	if result := f.mcpOn(t, "hardware_exec", map[string]any{"hardware_id": "router", "command": "uname -a"}); result.Status != http.StatusForbidden && (!result.IsError || !strings.Contains(result.Text, "hardware_read_only")) {
		t.Fatalf("read-only exec=%#v", result)
	}
	router.Access = domain.HardwareAccessReadWrite
	router.UpdatedAt = time.Now().UTC()
	if err := f.h.database.UpsertHardwareResource(f.h.ctx, router); err != nil {
		t.Fatal(err)
	}
	ok := decodeToolJSON(t, f.mcpOn(t, "hardware_exec", map[string]any{"hardware_id": "router", "command": "uname -a"}))
	if ok["exit_code"] != float64(0) || ok["stdout"] != "ran:uname -a" || ok["mode"] != "ssh_exec" || ok["timed_out"] != false {
		t.Fatalf("ssh exec=%v", ok)
	}
	failed := decodeToolJSON(t, f.mcpOn(t, "hardware_exec", map[string]any{"hardware_id": "router", "command": "fail"}))
	if failed["exit_code"] != float64(7) || failed["stderr"] != "boom" {
		t.Fatalf("ssh exec failure=%v", failed)
	}
}

func (f *materializeFixture) mcpOn(t *testing.T, name string, args map[string]any) coreMCPToolCall {
	t.Helper()
	return coreMCPCallTool(t, f.api.URL+"/api/v1/agent/hardware/mcp", f.token, name, args)
}
