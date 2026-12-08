package hardware

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type memoryRecorder struct {
	mu     sync.Mutex
	events []domain.HardwareIOEvent
}

type resizableConnection struct {
	net.Conn
	resize chan [2]int
}

func TestDecodeHexAcceptsCommonByteFormats(t *testing.T) {
	t.Parallel()
	data, err := decodeHex("A0 01, 0x05\nA6")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string([]byte{0xA0, 0x01, 0x05, 0xA6}) {
		t.Fatalf("decoded bytes = % X", data)
	}
}

func TestBase64FallbackInput(t *testing.T) {
	t.Parallel()
	device, bridge := net.Pipe()
	defer device.Close()
	defer bridge.Close()
	manager := NewManager(nil)
	key := attachmentKey("task-1", "board", "serial")
	session := &terminalSession{
		manager: manager, conn: device, transport: "serial", status: "running",
		attachments: map[string]attachment{
			key: {taskID: "task-1", hardwareID: "board"},
		},
		subscribers: map[string]liveSubscriber{},
	}
	manager.attachments[key] = session
	received := make(chan string, 1)
	go func() {
		buffer := make([]byte, 16)
		count, _ := bridge.Read(buffer)
		received <- string(buffer[:count])
	}()
	if err := manager.Send("task-1", "board", "serial", "G1tB", "base64", "web"); err != nil {
		t.Fatal(err)
	}
	select {
	case value := <-received:
		if value != "\x1b[A" {
			t.Fatalf("fallback payload = %q", value)
		}
	case <-time.After(time.Second):
		t.Fatal("fallback input timed out")
	}
}

func (connection *resizableConnection) Resize(cols, rows int) error {
	connection.resize <- [2]int{cols, rows}
	return nil
}

func (recorder *memoryRecorder) AppendHardwareIO(_ context.Context, item domain.HardwareIOEvent) (int64, error) {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	item.Sequence = int64(len(recorder.events) + 1)
	recorder.events = append(recorder.events, item)
	return item.Sequence, nil
}

func (recorder *memoryRecorder) contains(direction, data string) bool {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	for _, item := range recorder.events {
		if item.Direction == direction && item.Data == data {
			return true
		}
	}
	return false
}

func TestManagerSerialReadWriteAndPermission(t *testing.T) {
	t.Parallel()
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	manager.now = func() time.Time { return time.Date(2026, 9, 3, 0, 0, 0, 0, time.UTC) }
	device, bridge := net.Pipe()
	manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return device, nil }
	defer manager.Close()
	defer bridge.Close()

	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeSerial,
		Serial: domain.HardwareSerialConfig{Device: "COM3", Baudrate: 115200},
		Access: domain.HardwareAccessReadWrite,
	}
	status, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "serial", Group: group,
	})
	if err != nil || !status.Connected {
		t.Fatalf("connect: %#v %v", status, err)
	}
	go bridge.Write([]byte("boot ok\r\n"))
	waitForHardwareEvent(t, recorder, "rx", "boot ok\r\n")
	read := make(chan string, 1)
	go func() {
		buffer := make([]byte, 32)
		count, _ := bridge.Read(buffer)
		read <- string(buffer[:count])
	}()
	if err := manager.Send("task-1", "board", "serial", "help\r\n", "text", "web"); err != nil {
		t.Fatal(err)
	}
	if value := <-read; value != "help\r\n" {
		t.Fatalf("unexpected serial write %q", value)
	}
	manager.Disconnect("task-1", "board", "serial")
	if manager.Status("task-1", "board", "serial", false).Connected {
		t.Fatal("serial remained connected")
	}

	device2, bridge2 := net.Pipe()
	manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return device2, nil }
	defer bridge2.Close()
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "serial", Group: group, ReadOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Send("task-1", "board", "serial", "x", "text", "web"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected read-only error, got %v", err)
	}
}

func TestSharedHardwareAllowsOnlyOneReadWriteTask(t *testing.T) {
	manager := NewManager(&memoryRecorder{})
	device, bridge := net.Pipe()
	manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return device, nil }
	defer manager.Close()
	defer bridge.Close()
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeSerial,
		Serial: domain.HardwareSerialConfig{Device: "COM4", Baudrate: 115200},
		Access: domain.HardwareAccessReadWrite,
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: "binding-1", Transport: "serial", Group: group,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-2", HardwareID: "binding-2", Transport: "serial", Group: group,
	}); err == nil || !strings.Contains(err.Error(), "read-write access") {
		t.Fatalf("second read-write task was allowed: %v", err)
	}
	status, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-2", HardwareID: "binding-2", Transport: "serial", Group: group, ReadOnly: true,
	})
	if err != nil || !status.Connected || !status.ReadOnly {
		t.Fatalf("read-only attachment: %#v err=%v", status, err)
	}
	manager.Disconnect("task-1", "binding-1", "serial")
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-3", HardwareID: "binding-3", Transport: "serial", Group: group,
	}); err != nil {
		t.Fatalf("read-write lease was not released: %v", err)
	}
}

func TestManagerNetworkTelnetAndAutoLogin(t *testing.T) {
	t.Parallel()
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	client, server := net.Pipe()
	manager.dialNetwork = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	defer manager.Close()
	defer server.Close()
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeNetwork,
		Network:  domain.HardwareNetworkConfig{Host: "127.0.0.1", Port: 23, Protocol: domain.HardwareProtocolTelnet},
		Username: "root", Access: domain.HardwareAccessReadWrite,
	}
	go func() {
		buffer := make([]byte, 128)
		_, _ = server.Read(buffer)
		_, _ = server.Write([]byte("log"))
		_, _ = server.Write([]byte("in:"))
		_, _ = server.Read(buffer)
		_, _ = server.Write([]byte("pass"))
		_, _ = server.Write([]byte("word:"))
		_, _ = server.Read(buffer)
		_, _ = server.Write([]byte("welcome\r\n# "))
	}()
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "network", Group: group, Password: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	waitForHardwareEvent(t, recorder, "tx", "root\\r\\n")
	waitForHardwareEvent(t, recorder, "tx", "<password>\\r\\n")
	waitForHardwareLoginStatus(t, manager, "authenticated")
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	for _, item := range recorder.events {
		if item.Data == "secret\r\n" || item.Data == "secret" {
			t.Fatal("password leaked into hardware history")
		}
	}
}

func TestManagerExplicitSerialLoginWakesConsoleAndUsesConfiguredLineEnding(t *testing.T) {
	t.Parallel()
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	device, bridge := net.Pipe()
	manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return device, nil }
	defer manager.Close()
	defer bridge.Close()
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeSerial,
		Serial:   domain.HardwareSerialConfig{Device: "COM3", Baudrate: 115200},
		Username: "root", Access: domain.HardwareAccessReadWrite,
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "serial", Group: group, Password: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 3)
	go func() {
		buffer := make([]byte, 64)
		for index := 0; index < 3; index++ {
			count, _ := bridge.Read(buffer)
			received <- string(buffer[:count])
		}
	}()
	status, err := manager.Login("task-1", "board", "serial", LoginOptions{Wakeup: true, LineEnding: "lf", TimeoutSeconds: 5})
	if err != nil || status.LoginStatus != "waiting" {
		t.Fatalf("login: %#v %v", status, err)
	}
	if value := <-received; value != "\n" {
		t.Fatalf("wakeup = %q", value)
	}
	_, _ = bridge.Write([]byte("login:"))
	if value := <-received; value != "root\n" {
		t.Fatalf("username = %q", value)
	}
	_, _ = bridge.Write([]byte("password:"))
	if value := <-received; value != "secret\n" {
		t.Fatalf("password write mismatch")
	}
	_, _ = bridge.Write([]byte("ready\n# "))
	waitForHardwareLoginStatus(t, manager, "authenticated")
}

func TestManagerExplicitSerialLoginRecognizesExistingShell(t *testing.T) {
	t.Parallel()
	manager := NewManager(&memoryRecorder{})
	device, bridge := net.Pipe()
	manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return device, nil }
	defer manager.Close()
	defer bridge.Close()
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeSerial,
		Serial:   domain.HardwareSerialConfig{Device: "COM3", Baudrate: 115200},
		Username: "root", Access: domain.HardwareAccessReadWrite,
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "serial", Group: group, Password: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	wakeup := make(chan string, 1)
	go func() {
		buffer := make([]byte, 16)
		count, _ := bridge.Read(buffer)
		wakeup <- string(buffer[:count])
	}()
	if _, err := manager.Login("task-1", "board", "serial", LoginOptions{Wakeup: true, TimeoutSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	if value := <-wakeup; value != "\r\n" {
		t.Fatalf("unexpected wakeup %q", value)
	}
	_, _ = bridge.Write([]byte("[root@board:~]# "))
	waitForHardwareLoginStatus(t, manager, "authenticated")
}

func TestManagerSerialLoginStartsNewCyclesAndRetainsBinaryOutput(t *testing.T) {
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	device, bridge := net.Pipe()
	manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return device, nil }
	t.Cleanup(func() { _ = bridge.Close(); _ = manager.Close() })
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeSerial,
		Serial:   domain.HardwareSerialConfig{Device: "COM3", Baudrate: 115200},
		Username: "root", Access: domain.HardwareAccessReadWrite,
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "serial", Group: group,
	}); err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		t.Helper()
		_ = bridge.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.WriteString(bridge, text); err != nil {
			t.Fatal(err)
		}
	}
	writes := make(chan string, 4)
	go func() {
		buffer := make([]byte, 64)
		for {
			n, err := bridge.Read(buffer)
			if err != nil {
				return
			}
			writes <- string(buffer[:n])
		}
	}()
	wantUsername := func() {
		t.Helper()
		select {
		case value := <-writes:
			if value != "root\r\n" {
				t.Fatalf("unexpected login write %q", value)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("missing username after login prompt")
		}
	}
	login := func(force bool) error {
		_, err := manager.Login("task-1", "board", "serial", LoginOptions{Force: force})
		return err
	}
	write("ready\r\n# ")
	waitForHardwareLoginStatus(t, manager, "authenticated")
	write("\x00\xff\xe2")
	waitForHardwareEvent(t, recorder, "rx", "\x00\xff\xe2")
	if err := login(true); err != nil {
		t.Fatal(err)
	}
	waitForHardwareLoginStatus(t, manager, "waiting")
	write("\r\nboard login:")
	wantUsername()
	write("\r\n# ")
	waitForHardwareLoginStatus(t, manager, "authenticated")

	write("\r\nboard log")
	write("in:")
	waitForHardwareLoginStatus(t, manager, "login_required")
	if err := login(false); err != nil {
		t.Fatal(err)
	}
	wantUsername()
	write("\r\nLogin incorrect\r\nboard login:")
	waitForHardwareLoginStatus(t, manager, "failed")
	write("\r\nboard login:")
	if err := login(true); !errors.Is(err, ErrLoginRetryLimit) {
		t.Fatalf("a repeated login prompt reset the failure budget: %v", err)
	}
	write("\r\nStarting kernel ...\r\nboard login:")
	waitForHardwareLoginStatus(t, manager, "login_required")
	if err := login(false); err != nil {
		t.Fatal(err)
	}
	wantUsername()
	write("\r\n# ")
	waitForHardwareLoginStatus(t, manager, "authenticated")
}

func TestManagerNetworkSSHUsesInteractiveTerminal(t *testing.T) {
	t.Parallel()
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	client, server := net.Pipe()
	manager.openSSH = func(_ context.Context, endpoint, username, password, authMode string) (io.ReadWriteCloser, error) {
		if endpoint != "127.0.0.1:22" || username != "root" || password != "secret" || authMode != domain.HardwareSSHAuthPassword {
			t.Fatalf("unexpected SSH options: %s %s %s %s", endpoint, username, password, authMode)
		}
		return client, nil
	}
	defer manager.Close()
	defer server.Close()
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeNetwork,
		Network: domain.HardwareNetworkConfig{
			Host: "127.0.0.1", Port: 22, Protocol: domain.HardwareProtocolSSH, SSHAuth: domain.HardwareSSHAuthPassword,
		},
		Username: "root", Access: domain.HardwareAccessReadWrite,
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "network", Group: group, Password: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	go server.Write([]byte("shell ready\r\n"))
	waitForHardwareEvent(t, recorder, "rx", "shell ready\r\n")
}

func TestManagerNetworkADBUsesDeviceShell(t *testing.T) {
	t.Parallel()
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	client, server := net.Pipe()
	manager.openADB = func(_ context.Context, endpoint string) (io.ReadWriteCloser, error) {
		if endpoint != "192.0.2.44:5555" {
			t.Fatalf("unexpected ADB endpoint %q", endpoint)
		}
		return client, nil
	}
	defer manager.Close()
	defer server.Close()
	group := domain.HardwareGroup{
		ID: "phone", Mode: domain.HardwareModeNetwork,
		Network: domain.HardwareNetworkConfig{Host: "192.0.2.44", Protocol: domain.HardwareProtocolADB},
		Access:  domain.HardwareAccessReadWrite,
	}
	status, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "network", Group: group,
	})
	if err != nil || !status.Connected || status.LoginStatus != "authenticated" {
		t.Fatalf("connect ADB: %#v %v", status, err)
	}
	go server.Write([]byte("shell ready\r\n"))
	waitForHardwareEvent(t, recorder, "rx", "shell ready\r\n")
	received := make(chan string, 1)
	go func() {
		buffer := make([]byte, 64)
		count, _ := server.Read(buffer)
		received <- string(buffer[:count])
	}()
	if err := manager.Send("task-1", group.ID, "network", "getprop ro.product.model\r", "text", "web"); err != nil {
		t.Fatal(err)
	}
	if value := <-received; value != "getprop ro.product.model\r" {
		t.Fatalf("unexpected ADB input %q", value)
	}
}

func TestManagerLiveSubscriptionRawInputAndResize(t *testing.T) {
	t.Parallel()
	recorder := &memoryRecorder{}
	manager := NewManager(recorder)
	client, server := net.Pipe()
	resizable := &resizableConnection{Conn: client, resize: make(chan [2]int, 1)}
	manager.openSSH = func(_ context.Context, _, _, _, _ string) (io.ReadWriteCloser, error) {
		return resizable, nil
	}
	defer manager.Close()
	defer server.Close()
	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeNetwork,
		Network: domain.HardwareNetworkConfig{
			Host: "127.0.0.1", Port: 22, Protocol: domain.HardwareProtocolSSH, SSHAuth: domain.HardwareSSHAuthPassword,
		},
		Username: "root", Access: domain.HardwareAccessReadWrite,
	}
	if _, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: group.ID, Transport: "network", Group: group, Password: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	events, cancel, err := manager.Subscribe("task-1", group.ID, "network")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	go server.Write([]byte("\x1b[32mready\x1b[0m\r\n"))
	select {
	case event := <-events:
		if event.Type != "output" || string(event.Data) != "\x1b[32mready\x1b[0m\r\n" || event.Sequence == 0 {
			t.Fatalf("unexpected live event: %#v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("live output timed out")
	}
	read := make(chan string, 1)
	go func() {
		buffer := make([]byte, 32)
		count, _ := server.Read(buffer)
		read <- string(buffer[:count])
	}()
	if err := manager.SendRaw("task-1", group.ID, "network", []byte("\x03"), "websocket"); err != nil {
		t.Fatal(err)
	}
	if value := <-read; value != "\x03" {
		t.Fatalf("unexpected raw input %q", value)
	}
	if err := manager.Resize("task-1", group.ID, "network", 120, 40); err != nil {
		t.Fatal(err)
	}
	if size := <-resizable.resize; size != [2]int{120, 40} {
		t.Fatalf("unexpected resize %v", size)
	}
}

func TestTelnetCodecStripsNegotiation(t *testing.T) {
	t.Parallel()
	codec := newTelnetCodec(100, 28)
	output, reply := codec.Feed([]byte{'o', 'k', telnetIAC, telnetWILL, telnetEcho, '\r', '\n'})
	if string(output) != "ok\r\n" {
		t.Fatalf("unexpected output %q", output)
	}
	if len(reply) != 3 || reply[1] != telnetDO || reply[2] != telnetEcho {
		t.Fatalf("unexpected reply %v", reply)
	}
}

func TestStreamDecoderPreservesSplitUTF8Bytes(t *testing.T) {
	t.Parallel()
	var decoder streamDecoder
	firstText, firstBytes := decoder.Decode([]byte{0xe4, 0xb8})
	if firstText != "" || len(firstBytes) != 0 {
		t.Fatalf("partial rune emitted: %q %x", firstText, firstBytes)
	}
	secondText, secondBytes := decoder.Decode([]byte{0xad, '\r', '\n'})
	if secondText != "中\r\n" || string(secondBytes) != "中\r\n" {
		t.Fatalf("split rune lost: %q %x", secondText, secondBytes)
	}
}

func waitForHardwareEvent(t *testing.T, recorder *memoryRecorder, direction, data string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if recorder.contains(direction, data) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("event not recorded: %s %q", direction, data)
}

func waitForHardwareLoginStatus(t *testing.T, manager *Manager, expected string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if status := manager.Status("task-1", "board", "serial", false); status.LoginStatus == expected {
			return
		}
		if status := manager.Status("task-1", "board", "network", false); status.LoginStatus == expected {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("login status did not reach %s", expected)
}
