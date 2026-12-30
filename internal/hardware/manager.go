package hardware

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var (
	ErrNotConnected = errors.New("hardware terminal is not connected")
	ErrReadOnly     = errors.New("hardware terminal is read-only")
)

type Recorder interface {
	AppendHardwareIO(context.Context, domain.HardwareIOEvent) (int64, error)
}

// The file store assigns the sequence on admission and reports the actual
// write result later. Other recorders retain the synchronous contract.
type asyncRecorder interface {
	EnqueueHardwareIO(domain.HardwareIOEvent, func(error)) (int64, error)
	FlushHardwareIO(taskID, hardwareID, transport string)
}

type ConnectRequest struct {
	TaskID     string
	HardwareID string
	Transport  string
	Group      domain.HardwareGroup
	Password   string
	ReadOnly   bool
}

type LoginOptions struct {
	Cancel          bool     `json:"cancel,omitempty"`
	Force           bool     `json:"force,omitempty"`
	UsernamePrompts []string `json:"username_prompts"`
	PasswordPrompts []string `json:"password_prompts"`
	SuccessPrompts  []string `json:"success_prompts"`
	FailurePrompts  []string `json:"failure_prompts"`
	LineEnding      string   `json:"line_ending"`
	Wakeup          bool     `json:"wakeup"`
	TimeoutSeconds  int      `json:"timeout_seconds"`
	Retries         int      `json:"retries"`
}

type LiveEvent struct {
	Sequence int64
	Type     string
	Data     []byte
	Status   domain.HardwareTerminalStatus
}

type attachment struct {
	taskID     string
	hardwareID string
	readOnly   bool
}

type liveSubscriber struct {
	attachment attachment
	events     chan LiveEvent
}

type terminalSession struct {
	manager        *Manager
	targetKey      string
	endpoint       string
	transport      string
	protocol       string
	sshAuth        string
	username       string
	password       string
	baudrate       int
	conn           io.ReadWriteCloser
	codec          *telnetCodec
	promptDecoder  streamDecoder
	outputRedactor *secretStream
	startedAt      time.Time

	mu              sync.RWMutex
	writeMu         sync.Mutex
	recordMu        sync.Mutex // order admission and broadcast with detach
	closeMu         sync.Mutex // wait for a concurrent EOF shutdown to finish draining
	attachments     map[string]attachment
	subscribers     map[string]liveSubscriber
	status          string
	lastError       string
	updatedAt       time.Time
	closing         bool
	usernameSent    bool
	passwordSent    bool
	automaticWrite  bool
	loginBuffer     string
	loginStatus     string
	loginError      string
	loginOptions    LoginOptions
	loginAttempts   int
	loginGeneration int
	loginArmed      bool
	loginImplicit   bool
	loginOwner      string
	loginDone       chan struct{}
	// recordError is the latest storage failure, cleared on the next
	// successfully stored event.
	recordError string
}

type Manager struct {
	recorder Recorder
	now      func() time.Time
	logger   *slog.Logger

	// recordFailures counts terminal events that could not be stored.
	// The live output is still delivered; the failure is logged (rate
	// limited) and shown on the session status as record_error.
	recordFailures   atomic.Int64
	recordLogMu      sync.Mutex
	recordLoggedAt   time.Time
	recordSuppressed int64

	openSerial  func(string, int) (io.ReadWriteCloser, error)
	dialNetwork func(context.Context, string, string) (net.Conn, error)
	openSSH     func(context.Context, string, string, string, string) (io.ReadWriteCloser, error)
	openADB     func(context.Context, string) (io.ReadWriteCloser, error)
	// openADBUSB opens a shell on a USB-attached device by serial. It is kept
	// separate from openADB so a USB target never goes through adb connect.
	openADBUSB func(context.Context, string) (io.ReadWriteCloser, error)
	// openADBTCP opens a shell on a classic network ADB host:port without
	// pairing or mDNS port discovery.
	openADBTCP func(context.Context, string) (io.ReadWriteCloser, error)
	// dialSSHCommand opens a short-lived authenticated SSH client for one
	// non-interactive command when no terminal is connected. Nil uses the
	// real dialer.
	dialSSHCommand func(context.Context, string, string, string, string) (sshCommandRunner, io.Closer, error)

	mu          sync.Mutex
	sessions    map[string]*terminalSession
	closing     map[string]chan struct{} // targets awaiting last detach
	attachments map[string]*terminalSession
}

func NewManager(recorder Recorder) *Manager {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	return &Manager{
		recorder:   recorder,
		now:        time.Now,
		logger:     slog.Default(),
		openSerial: openSerial,
		dialNetwork: func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, address)
		},
		openSSH:     openSSHTerminal,
		openADB:     openADBTerminal,
		openADBUSB:  openADBUSBTerminal,
		openADBTCP:  openADBTCPTerminal,
		sessions:    map[string]*terminalSession{},
		closing:     make(map[string]chan struct{}),
		attachments: map[string]*terminalSession{},
	}
}

func (manager *Manager) SerialPorts() []domain.SerialPort {
	result := listSerialPorts()
	if result == nil {
		return []domain.SerialPort{}
	}
	return result
}

func (manager *Manager) Connect(ctx context.Context, request ConnectRequest) (domain.HardwareTerminalStatus, error) {
	if request.TaskID == "" || request.HardwareID == "" {
		return domain.HardwareTerminalStatus{}, fmt.Errorf("task and hardware ids are required")
	}
	if !request.Group.Supports(request.Transport) {
		return domain.HardwareTerminalStatus{}, fmt.Errorf("hardware group does not support %s", request.Transport)
	}
	targetKey, endpoint, protocol, baudrate, err := sessionTarget(request.Group, request.Transport)
	if err != nil {
		return domain.HardwareTerminalStatus{}, err
	}
	attachmentKey := attachmentKey(request.TaskID, request.HardwareID, request.Transport)
	sshAuth := normalizeSSHAuth(request.Group.Network.SSHAuth)

	for {
		manager.mu.Lock()
		// Only a reconnect to the same target must wait for the old handle.
		if done := manager.closing[targetKey]; done != nil {
			manager.mu.Unlock()
			select {
			case <-ctx.Done():
				return domain.HardwareTerminalStatus{}, ctx.Err()
			case <-done:
				continue
			}
		}
		current := manager.attachments[attachmentKey]
		if current == nil {
			break
		}
		if current.targetKey == targetKey && current.isConnected() {
			status := current.statusFor(request.TaskID, request.HardwareID, request.ReadOnly)
			manager.mu.Unlock()
			return status, nil
		}
		finish := manager.detachLocked(attachmentKey, current)
		manager.mu.Unlock()
		finish()
		// Another Connect may have won the attachment during cleanup.
	}
	if current := manager.sessions[targetKey]; current != nil && current.isConnected() {
		if current.username != request.Group.Username || current.password != request.Password ||
			current.sshAuth != sshAuth || current.baudrate != baudrate {
			manager.mu.Unlock()
			return domain.HardwareTerminalStatus{}, fmt.Errorf("%s is already connected with different settings", endpoint)
		}
		current.mu.Lock()
		if !request.ReadOnly {
			for key, existing := range current.attachments {
				if key != attachmentKey && !existing.readOnly {
					current.mu.Unlock()
					manager.mu.Unlock()
					return domain.HardwareTerminalStatus{}, fmt.Errorf("%s is already attached to another task for read-write access", endpoint)
				}
			}
		}
		current.attachments[attachmentKey] = attachment{
			taskID: request.TaskID, hardwareID: request.HardwareID, readOnly: request.ReadOnly,
		}
		current.mu.Unlock()
		manager.attachments[attachmentKey] = current
		status := current.statusFor(request.TaskID, request.HardwareID, request.ReadOnly)
		manager.mu.Unlock()
		current.record("system", "attached to shared hardware terminal", "runtime", nil, nil)
		return status, nil
	}

	var connection io.ReadWriteCloser
	if request.Transport == domain.HardwareTransportSerial {
		connection, err = manager.openSerial(request.Group.Serial.Device, baudrate)
	} else if protocol == domain.HardwareProtocolSSH {
		connection, err = manager.openSSH(ctx, endpoint, request.Group.Username, request.Password, sshAuth)
	} else if protocol == domain.HardwareProtocolADB && request.Group.Network.ADBUSB() {
		connection, err = manager.openADBUSB(ctx, request.Group.Network.ADBSerial)
	} else if protocol == domain.HardwareProtocolADB && request.Group.Network.ADBTCP() {
		connection, err = manager.openADBTCP(ctx, endpoint)
	} else if protocol == domain.HardwareProtocolADB {
		connection, err = manager.openADB(ctx, endpoint)
	} else {
		connection, err = manager.dialNetwork(ctx, "tcp", endpoint)
	}
	if err != nil {
		manager.mu.Unlock()
		return domain.HardwareTerminalStatus{}, fmt.Errorf("connect %s: %w", endpoint, redactHardwareError(err, request.Password))
	}
	if resolved, ok := connection.(interface{ ResolvedEndpoint() string }); ok {
		if value := strings.TrimSpace(resolved.ResolvedEndpoint()); value != "" {
			endpoint = value
		}
	}
	now := manager.now().UTC()
	session := &terminalSession{
		manager: manager, targetKey: targetKey, endpoint: endpoint, transport: request.Transport,
		protocol: protocol, sshAuth: sshAuth, username: request.Group.Username, password: request.Password, baudrate: baudrate,
		conn: connection, startedAt: now, updatedAt: now, status: "running",
		attachments: map[string]attachment{
			attachmentKey: {taskID: request.TaskID, hardwareID: request.HardwareID, readOnly: request.ReadOnly},
		},
		subscribers: map[string]liveSubscriber{},
	}
	session.loginOptions = normalizeLoginOptions(LoginOptions{})
	session.outputRedactor = newSecretStream(session.password)
	if session.password != "" && session.username == session.password {
		// The only exemption from receive-side masking: a shell prompt such as
		// "root@host:" when the username equals the password. It applies to
		// authenticated sessions with no login attempt armed; see secretStream.
		session.outputRedactor.promptAllowed = session.promptReleaseAllowed
	}
	if protocol == domain.HardwareProtocolSSH || protocol == domain.HardwareProtocolADB {
		session.loginStatus = "authenticated"
	} else if session.username != "" || session.password != "" {
		if request.ReadOnly {
			session.loginStatus = "read_only"
		} else {
			session.armLoginLocked(session.loginOptions, attachmentKey, 1, true)
		}
	} else {
		session.loginStatus = "not_configured"
	}

	if protocol == domain.HardwareProtocolTelnet {
		session.codec = newTelnetCodec(100, 28)
	}
	manager.sessions[targetKey] = session
	manager.attachments[attachmentKey] = session
	manager.mu.Unlock()

	session.record("system", "hardware terminal connected", "runtime", nil, nil)
	if session.codec != nil {
		_ = session.writeRaw(session.codec.InitialNegotiation())
	}
	session.mu.RLock()
	loginWaiting, generation, seconds, done := session.loginArmed, session.loginGeneration, session.loginOptions.TimeoutSeconds, session.loginDone
	session.mu.RUnlock()
	go session.readLoop()
	if loginWaiting {
		go session.loginTimeout(generation, seconds, done)
	}

	return session.statusFor(request.TaskID, request.HardwareID, request.ReadOnly), nil
}

func (manager *Manager) Status(taskID, hardwareID, transport string, readOnly bool) domain.HardwareTerminalStatus {
	key := attachmentKey(taskID, hardwareID, transport)
	manager.mu.Lock()
	session := manager.attachments[key]
	manager.mu.Unlock()
	if session == nil {
		return domain.HardwareTerminalStatus{
			TaskID: taskID, HardwareID: hardwareID, Transport: transport,
			Status: "disconnected", ReadOnly: readOnly,
		}
	}
	return session.statusFor(taskID, hardwareID, readOnly)
}

func (manager *Manager) Send(taskID, hardwareID, transport, data, encoding, source string) error {
	key := attachmentKey(taskID, hardwareID, transport)
	manager.mu.Lock()
	session := manager.attachments[key]
	manager.mu.Unlock()
	if session == nil {
		return ErrNotConnected
	}
	session.mu.RLock()
	item, ok := session.attachments[key]
	connected := !session.closing && session.status == "running"
	session.mu.RUnlock()
	if !ok || !connected {
		return ErrNotConnected
	}
	if item.readOnly {
		return ErrReadOnly
	}
	if encoding == "" {
		encoding = "text"
	}
	var payload []byte
	switch encoding {
	case "text":
		payload = []byte(data)
	case "hex":
		if transport != domain.HardwareTransportSerial {
			return fmt.Errorf("%w: hex is supported for serial only", ErrHardwareEncodingInvalid)
		}
		var err error
		payload, err = decodeHex(data)
		if err != nil {
			return fmt.Errorf("%w: hex data is invalid", ErrHardwareEncodingInvalid)
		}
	case "base64":
		var err error
		payload, err = base64.StdEncoding.DecodeString(data)
		if err != nil {
			return fmt.Errorf("%w: base64 data is invalid", ErrHardwareEncodingInvalid)
		}
	default:
		return fmt.Errorf("%w: unsupported encoding", ErrHardwareEncodingInvalid)
	}
	if len(payload) == 0 {
		return fmt.Errorf("hardware input is empty")
	}
	if len(payload) > 64*1024 {
		return fmt.Errorf("hardware input exceeds 64 KiB")
	}
	display := data
	if encoding == "hex" {
		display = strings.ToUpper(hex.EncodeToString(payload))
	} else if encoding == "base64" {
		display = strings.ToValidUTF8(string(payload), "\uFFFD")
	}
	return session.sendPayload(payload, display, source)
}

func (manager *Manager) SendRaw(taskID, hardwareID, transport string, payload []byte, source string) error {
	if len(payload) == 0 {
		return nil
	}
	if len(payload) > 64*1024 {
		return fmt.Errorf("hardware input exceeds 64 KiB")
	}
	key := attachmentKey(taskID, hardwareID, transport)
	manager.mu.Lock()
	session := manager.attachments[key]
	manager.mu.Unlock()
	if session == nil {
		return ErrNotConnected
	}
	session.mu.RLock()
	item, ok := session.attachments[key]
	session.mu.RUnlock()
	if !ok {
		return ErrNotConnected
	}
	if item.readOnly {
		return ErrReadOnly
	}
	display := strings.ToValidUTF8(string(payload), "\uFFFD")
	return session.sendPayload(payload, display, source)
}

func (manager *Manager) Subscribe(
	taskID, hardwareID, transport string,
) (<-chan LiveEvent, func(), error) {
	key := attachmentKey(taskID, hardwareID, transport)
	manager.mu.Lock()
	session := manager.attachments[key]
	manager.mu.Unlock()
	if session == nil {
		return nil, nil, ErrNotConnected
	}
	session.mu.Lock()
	item, ok := session.attachments[key]
	if !ok || session.closing {
		session.mu.Unlock()
		return nil, nil, ErrNotConnected
	}
	id := domain.NewID("hardware_subscriber")
	events := make(chan LiveEvent, 256)
	session.subscribers[id] = liveSubscriber{attachment: item, events: events}
	session.mu.Unlock()
	cancel := func() {
		session.mu.Lock()
		if _, exists := session.subscribers[id]; exists {
			delete(session.subscribers, id)
		}
		session.mu.Unlock()
	}
	return events, cancel, nil
}

func (manager *Manager) Resize(taskID, hardwareID, transport string, cols, rows int) error {
	key := attachmentKey(taskID, hardwareID, transport)
	manager.mu.Lock()
	session := manager.attachments[key]
	manager.mu.Unlock()
	if session == nil {
		return ErrNotConnected
	}
	if cols < 20 {
		cols = 20
	}
	if cols > 320 {
		cols = 320
	}
	if rows < 8 {
		rows = 8
	}
	if rows > 120 {
		rows = 120
	}
	if session.codec != nil {
		if payload := session.codec.Resize(cols, rows); len(payload) > 0 {
			return session.writeRaw(payload)
		}
	}
	if value, ok := session.conn.(interface{ Resize(int, int) error }); ok {
		return value.Resize(cols, rows)
	}
	return nil
}

func (manager *Manager) Disconnect(taskID, hardwareID, transport string) {
	key := attachmentKey(taskID, hardwareID, transport)
	manager.mu.Lock()
	session := manager.attachments[key]
	if session == nil {
		manager.mu.Unlock()
		return
	}
	finish := manager.detachLocked(key, session)
	manager.mu.Unlock()
	finish()
}

func (manager *Manager) DisconnectTask(taskID string) {
	manager.DisconnectTaskExcept(taskID, nil)
}

// DisconnectTaskExcept preserves unchanged bindings while also removing live
// attachments whose binding row has already disappeared. Callers pass only IDs
// whose resource identity is unchanged after a successful binding update.
func (manager *Manager) DisconnectTaskExcept(taskID string, keepIDs []string) {
	keep := map[string]bool{}
	for _, id := range keepIDs {
		keep[id] = true
	}
	var cleanups []func()
	manager.mu.Lock()
	for key, session := range manager.attachments {
		if strings.HasPrefix(key, taskID+"\x00") {
			parts := strings.Split(key, "\x00")
			if len(parts) == 3 && keep[parts[1]] {
				continue
			}
			cleanups = append(cleanups, manager.detachLocked(key, session))
		}
	}
	manager.mu.Unlock()
	for _, finish := range cleanups {
		finish()
	}
}

func (manager *Manager) Close() error {
	manager.mu.Lock()
	sessions := make([]*terminalSession, 0, len(manager.sessions))
	for _, session := range manager.sessions {
		sessions = append(sessions, session)
	}
	var pending []chan struct{}
	for _, done := range manager.closing {
		pending = append(pending, done)
	}
	manager.sessions = map[string]*terminalSession{}
	manager.attachments = map[string]*terminalSession{}
	manager.mu.Unlock()
	for _, session := range sessions {
		session.close("service shutdown")
	}
	for _, done := range pending {
		<-done
	}
	return nil
}

// Run the returned cleanup outside manager.mu. Close can wait for a pending
// port operation or for a concurrent EOF shutdown holding session.closeMu.
func (manager *Manager) detachLocked(key string, session *terminalSession) func() {
	session.recordMu.Lock()
	delete(manager.attachments, key)
	session.mu.Lock()
	if session.loginOwner == key && session.loginArmed {
		session.stopLoginLocked("cancelled", "")
	}
	target := session.attachments[key]
	delete(session.attachments, key)
	for id, sub := range session.subscribers {
		if sub.attachment == target {
			close(sub.events)
			delete(session.subscribers, id)
		}
	}
	remaining := len(session.attachments)
	session.mu.Unlock()
	session.recordMu.Unlock()
	if remaining > 0 {
		return func() { session.flush(target) }
	}
	targetKey := session.targetKey
	var done chan struct{}
	if manager.sessions[targetKey] == session {
		delete(manager.sessions, targetKey)
		done = make(chan struct{})
		manager.closing[targetKey] = done
	}
	return func() {
		session.close("hardware terminal disconnected")
		session.flush(target)
		if done != nil {
			manager.mu.Lock()
			delete(manager.closing, targetKey)
			close(done)
			manager.mu.Unlock()
		}
	}
}

func (session *terminalSession) flush(target attachment) {
	if recorder, ok := session.manager.recorder.(asyncRecorder); ok {
		recorder.FlushHardwareIO(target.taskID, target.hardwareID, session.transport)
	}
}

func (session *terminalSession) isConnected() bool {
	session.mu.RLock()
	defer session.mu.RUnlock()
	return !session.closing && session.status == "running"
}

func (session *terminalSession) statusFor(taskID, hardwareID string, readOnly bool) domain.HardwareTerminalStatus {
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.statusForLocked(taskID, hardwareID, readOnly)
}

func (session *terminalSession) statusForLocked(taskID, hardwareID string, readOnly bool) domain.HardwareTerminalStatus {
	return domain.HardwareTerminalStatus{
		TaskID: taskID, HardwareID: hardwareID, Transport: session.transport,
		Endpoint: session.endpoint, Status: session.status, Connected: !session.closing && session.status == "running",
		ReadOnly: readOnly, Error: redactSecretText(session.lastError, session.password), StartedAt: session.startedAt, UpdatedAt: session.updatedAt,
		LoginStatus: session.loginStatus, LoginError: redactSecretText(session.loginError, session.password),
		RecordError: redactSecretText(session.recordError, session.password),
	}
}

// promptReleaseAllowed is consulted by the receive redactor when a credential
// match completes at a prompt boundary. Login windows never qualify.
func (session *terminalSession) promptReleaseAllowed() bool {
	session.mu.RLock()
	defer session.mu.RUnlock()
	return !session.closing && !session.loginArmed && session.loginStatus == "authenticated"
}

func (session *terminalSession) readLoop() {
	buffer := make([]byte, 4096)
	for {
		count, err := session.conn.Read(buffer)
		if count > 0 {
			payload := append([]byte(nil), buffer[:count]...)
			if session.codec != nil {
				var reply []byte
				payload, reply = session.codec.Feed(payload)
				if len(reply) > 0 {
					_ = session.writeRaw(reply)
				}
			}
			session.maybeAutoLogin(payload)
			output := session.outputRedactor.Feed(payload)
			source := "runtime"
			if session.outputRedactor.takeExempted() {
				source = sourcePromptReleased
			}
			session.recordOutput(output, source)
		}
		if err != nil {
			session.recordOutput(session.outputRedactor.Finish(), "runtime")
			if session.isClosing() {
				return
			}
			if errors.Is(err, io.EOF) {
				session.close("hardware terminal disconnected")
			} else {
				session.fail(err)
			}
			return
		}
	}
}

// sourcePromptReleased marks receive records whose shell prompt user part was
// released by the ingest redactor (username equals password). History replay
// keeps those records as stored instead of masking them again; readers see
// the public source "runtime".
const sourcePromptReleased = "runtime-prompt"

func (session *terminalSession) recordOutput(raw []byte, source string) {
	// Bound each retained record after credential masking. Even hex output of
	// a whole record fits in a terminal-read page.
	const maxRecordBytes = 4096
	for len(raw) > 0 {
		size := min(len(raw), maxRecordBytes)
		session.record("rx", "", source, raw[:size], nil)
		raw = raw[size:]
	}
}

func normalizeLoginOptions(options LoginOptions) LoginOptions {
	if len(options.UsernamePrompts) == 0 {
		options.UsernamePrompts = []string{"login:", "username:"}
	}
	if len(options.PasswordPrompts) == 0 {
		options.PasswordPrompts = []string{"password:"}
	}
	if len(options.SuccessPrompts) == 0 {
		options.SuccessPrompts = []string{"# ", "$ "}
	}
	if len(options.FailurePrompts) == 0 {
		options.FailurePrompts = []string{"login incorrect", "authentication failed", "access denied"}
	}
	switch options.LineEnding {
	case "cr", "lf", "crlf":
	default:
		options.LineEnding = "crlf"
	}
	if options.TimeoutSeconds < 3 || options.TimeoutSeconds > 300 {
		options.TimeoutSeconds = 30
	}
	if options.Retries < 1 {
		options.Retries = 1
	}
	if options.Retries > 3 {
		options.Retries = 3
	}
	return options
}

func matchesLoginPrompt(lower string, prompts []string) bool {
	for _, prompt := range prompts {
		if value := strings.ToLower(strings.TrimSpace(prompt)); value != "" && strings.HasSuffix(strings.TrimSpace(lower), value) {
			return true
		}
	}
	return false
}

func containsLoginPrompt(lower string, prompts []string) bool {
	for _, prompt := range prompts {
		if value := strings.ToLower(strings.TrimSpace(prompt)); value != "" && strings.Contains(lower, value) {
			return true
		}
	}
	return false
}

func appendLoginBuffer(current, value string) string {
	current += value
	if len(current) > 2048 {
		current = current[len(current)-2048:]
	}
	return current
}

func loginLineEnding(value string) string {
	switch value {
	case "cr":
		return "\r"
	case "lf":
		return "\n"
	default:
		return "\r\n"
	}
}

func displayLineEnding(value string) string {
	switch value {
	case "cr":
		return "\\r"
	case "lf":
		return "\\n"
	default:
		return "\\r\\n"
	}
}

func (session *terminalSession) sendPayload(payload []byte, display, source string) error {
	wire := payload
	if session.codec != nil {
		wire = session.codec.Encode(payload)
	}
	session.writeMu.Lock()
	defer session.writeMu.Unlock()
	if err := session.writeRawLocked(wire); err != nil {
		return err
	}
	session.record("tx", display, source, nil, nil)
	return nil
}

func (session *terminalSession) writeRaw(payload []byte) error {
	session.writeMu.Lock()
	defer session.writeMu.Unlock()
	return session.writeRawLocked(payload)
}

func (session *terminalSession) writeRawLocked(payload []byte) error {
	for len(payload) > 0 {
		count, err := session.conn.Write(payload)
		if err != nil {
			session.fail(err)
			return redactHardwareError(err, session.password)
		}
		if count <= 0 {
			err = io.ErrShortWrite
			session.fail(err)
			return redactHardwareError(err, session.password)
		}
		payload = payload[count:]
	}
	return nil
}

func (session *terminalSession) record(direction, data, source string, raw []byte, only *attachment) {
	data = redactSecretText(data, session.password)
	// Receive output already passed the stream redactor. Only records that it
	// marked as a released prompt skip this second whole-record pass.
	if len(raw) > 0 && session.password != "" && source != sourcePromptReleased {
		raw = bytes.ReplaceAll(raw, []byte(session.password), []byte(secretMaskFor(session.password)))
	}
	if direction == "rx" {
		if len(raw) == 0 {
			return
		}
		data = string(raw)
	} else if strings.TrimSpace(data) == "" {
		return
	}
	session.recordMu.Lock()
	defer session.recordMu.Unlock()
	session.mu.RLock()
	if session.closing && direction != "system" {
		session.mu.RUnlock()
		return
	}
	targets := make([]attachment, 0, len(session.attachments))
	if only != nil {
		targets = append(targets, *only)
	} else {
		for _, item := range session.attachments {
			targets = append(targets, item)
		}
	}
	session.mu.RUnlock()
	now := session.manager.now().UTC()
	for _, target := range targets {
		var sequence int64
		if session.manager.recorder == nil {
			if direction == "rx" && len(raw) > 0 {
				session.broadcastOutput(target, sequence, raw)
			}
			continue
		}
		event := domain.HardwareIOEvent{
			ID: domain.NewID("hardware_io"), TaskID: target.taskID, HardwareID: target.hardwareID,
			Transport: session.transport, Direction: direction, Data: data, Encoding: "text",
			Source: source, CreatedAt: now,
		}
		var recordErr error
		if recorder, ok := session.manager.recorder.(asyncRecorder); ok {
			complete := func(err error) {
				if session.noteRecordResult(target, direction, err) {
					session.broadcastStatus()
				}
			}
			sequence, recordErr = recorder.EnqueueHardwareIO(event, complete)
			if recordErr != nil {
				complete(recordErr)
			}
		} else {
			sequence, recordErr = session.manager.recorder.AppendHardwareIO(context.Background(), event)
			session.noteRecordResult(target, direction, recordErr)
		}
		if direction == "rx" && len(raw) > 0 {
			session.broadcastOutput(target, sequence, raw)
		}
	}
	session.mu.Lock()
	session.updatedAt = now
	session.mu.Unlock()
}

func (session *terminalSession) fail(err error) {
	session.mu.Lock()
	if session.closing {
		session.mu.Unlock()
		return
	}
	session.status = "error"
	session.lastError = redactSecretText(err.Error(), session.password)
	session.stopLoginLocked("failed", "hardware connection failed")
	session.updatedAt = session.manager.now().UTC()
	session.mu.Unlock()
	session.record("system", "hardware terminal error: "+redactSecretText(err.Error(), session.password), "runtime", nil, nil)
	session.broadcastStatus()
	_ = session.conn.Close()
}

func (session *terminalSession) close(reason string) {
	session.closeMu.Lock()
	defer session.closeMu.Unlock()
	session.mu.Lock()
	if session.closing {
		session.mu.Unlock()
		return
	}
	session.stopLoginLocked("cancelled", "")
	session.closing = true
	session.status = "disconnected"
	session.updatedAt = session.manager.now().UTC()
	session.mu.Unlock()
	_ = session.conn.Close()
	session.record("system", reason, "runtime", nil, nil)
	session.broadcastStatus()
	session.mu.RLock()
	targets := make([]attachment, 0, len(session.attachments))
	for _, target := range session.attachments {
		targets = append(targets, target)
	}
	session.mu.RUnlock()
	for _, target := range targets {
		session.flush(target)
	}
}

func (session *terminalSession) broadcastOutput(target attachment, sequence int64, data []byte) {
	session.mu.Lock()
	defer session.mu.Unlock()
	event := LiveEvent{Sequence: sequence, Type: "output", Data: append([]byte(nil), data...)}
	for id, sub := range session.subscribers {
		if sub.attachment.taskID == target.taskID && sub.attachment.hardwareID == target.hardwareID {
			session.publishLocked(id, sub, event)
		}
	}
}

func (session *terminalSession) broadcastStatus() {
	session.mu.Lock()
	defer session.mu.Unlock()
	for id, sub := range session.subscribers {
		a := sub.attachment
		session.publishLocked(id, sub, LiveEvent{Type: "status", Status: session.statusForLocked(a.taskID, a.hardwareID, a.readOnly)})
	}
}

// A slow reader must resume from its last delivered cursor. Silently dropping
// a frame would let later cursors advance past the gap.
func (session *terminalSession) publishLocked(id string, sub liveSubscriber, event LiveEvent) {
	select {
	case sub.events <- event:
	default:
		close(sub.events)
		delete(session.subscribers, id)
	}
}

func (session *terminalSession) isClosing() bool {
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.closing
}

func attachmentKey(taskID, hardwareID, transport string) string {
	return taskID + "\x00" + hardwareID + "\x00" + transport
}

func sessionTarget(group domain.HardwareGroup, transport string) (key, endpoint, protocol string, baudrate int, err error) {
	switch transport {
	case domain.HardwareTransportSerial:
		endpoint = strings.TrimSpace(group.Serial.Device)
		baudrate = group.Serial.Baudrate
		if baudrate <= 0 {
			baudrate = 115200
		}
		if endpoint == "" {
			err = fmt.Errorf("serial device is required")
			return
		}
		key = "serial:" + strings.ToLower(endpoint)
	case domain.HardwareTransportNetwork:
		host := strings.TrimSpace(group.Network.Host)
		protocol = strings.TrimSpace(group.Network.Protocol)
		if protocol == "" {
			protocol = domain.HardwareProtocolTelnet
		}
		if protocol != domain.HardwareProtocolTelnet &&
			protocol != domain.HardwareProtocolRaw &&
			protocol != domain.HardwareProtocolSSH &&
			protocol != domain.HardwareProtocolADB {
			err = fmt.Errorf("unsupported network protocol %q", protocol)
			return
		}
		if group.Network.ADBUSB() {
			// USB direct is addressed by serial only; host and port are unused.
			serial := strings.TrimSpace(group.Network.ADBSerial)
			if !domain.ValidADBUSBSerial(serial) {
				err = fmt.Errorf("ADB USB device serial is required")
				return
			}
			endpoint = USBDisplayEndpoint(serial)
			key = "network:adb-usb:" + serial
			return
		}
		port := group.Network.Port
		if port <= 0 {
			port = defaultNetworkPort(protocol)
		}
		if host == "" {
			err = fmt.Errorf("network host is required")
			return
		}
		endpoint = net.JoinHostPort(host, strconv.Itoa(port))
		key = "network:" + protocol + ":" + strings.ToLower(endpoint)
	default:
		err = fmt.Errorf("unsupported hardware transport %q", transport)
	}
	return
}

func defaultNetworkPort(protocol string) int {
	switch protocol {
	case domain.HardwareProtocolSSH:
		return 22
	case domain.HardwareProtocolADB:
		return 5555
	default:
		return 23
	}
}

func decodeHex(value string) ([]byte, error) {
	replacer := strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "", "0x", "", "0X", "", ",", "")
	value = replacer.Replace(value)
	if len(value)%2 != 0 {
		return nil, fmt.Errorf("hex input must contain complete bytes")
	}
	data, err := hex.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("invalid hex input: %w", err)
	}
	return data, nil
}

func normalizeSSHAuth(value string) string {
	switch strings.TrimSpace(value) {
	case domain.HardwareSSHAuthPassword:
		return domain.HardwareSSHAuthPassword
	case domain.HardwareSSHAuthKey:
		return domain.HardwareSSHAuthKey
	default:
		return domain.HardwareSSHAuthAuto
	}
}

type streamDecoder struct {
	pending []byte
}

func (decoder *streamDecoder) Decode(chunk []byte) (string, []byte) {
	combined := append(append([]byte(nil), decoder.pending...), chunk...)
	data := combined
	decoder.pending = nil
	var output strings.Builder
	for len(data) > 0 {
		if !utf8.FullRune(data) {
			decoder.pending = append([]byte(nil), data...)
			break
		}
		runeValue, size := utf8.DecodeRune(data)
		if runeValue == utf8.RuneError && size == 1 {
			output.WriteRune(utf8.RuneError)
			data = data[1:]
			continue
		}
		output.Write(data[:size])
		data = data[size:]
	}
	consumed := len(combined) - len(decoder.pending)
	return output.String(), append([]byte(nil), combined[:consumed]...)
}

// RecordFailures reports how many terminal events could not be stored.
func (manager *Manager) RecordFailures() int64 {
	return manager.recordFailures.Load()
}

// noteRecordResult makes a storage failure visible: it counts it, logs it at
// most once a minute and keeps the latest message on the session status
// until a later event is stored again. Return whether subscribers need a
// status update.
func (session *terminalSession) noteRecordResult(target attachment, direction string, err error) bool {
	manager := session.manager
	session.mu.Lock()
	previous := session.recordError
	if err == nil {
		session.recordError = ""
		session.mu.Unlock()
		return previous != ""
	}
	err = redactHardwareError(err, session.password)
	session.recordError = "terminal output could not be saved: " + err.Error()
	changed := previous != session.recordError
	session.mu.Unlock()
	manager.recordFailures.Add(1)
	now := manager.now()
	manager.recordLogMu.Lock()
	emit := now.Sub(manager.recordLoggedAt) >= time.Minute
	suppressed := manager.recordSuppressed
	if emit {
		manager.recordLoggedAt = now
		manager.recordSuppressed = 0
	} else {
		manager.recordSuppressed++
	}
	manager.recordLogMu.Unlock()
	if emit && manager.logger != nil {
		manager.logger.Warn("hardware terminal output could not be stored",
			"task_id", target.taskID, "hardware_id", target.hardwareID, "transport", session.transport,
			"direction", direction, "error", err, "suppressed_since_last_log", suppressed)
	}
	return changed
}
