package hardware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const adbExecutableEnvironment = "AHA2_ADB_PATH"

const (
	MaxADBExecOutputBytes = 16 * 1024 * 1024
	maxADBExecTimeout     = 120 * time.Second
)

var ErrADBOutputTooLarge = errors.New("ADB command output exceeds limit")

type ADBExecResult struct {
	Endpoint string
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	Duration time.Duration
}

type adbTerminal struct {
	command  *exec.Cmd
	stdin    io.WriteCloser
	output   *io.PipeReader
	writer   *io.PipeWriter
	done     chan struct{}
	once     sync.Once
	endpoint string
}

func ExecuteADB(ctx context.Context, endpoint string, arguments []string, input []byte, timeout time.Duration) (ADBExecResult, error) {
	if len(arguments) == 0 {
		return ADBExecResult{}, fmt.Errorf("ADB command arguments are required")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > maxADBExecTimeout {
		timeout = maxADBExecTimeout
	}
	executable, err := resolveADBExecutable()
	if err != nil {
		return ADBExecResult{}, err
	}
	return executeADBWithExecutable(ctx, executable, endpoint, arguments, input, timeout)
}

func executeADBWithExecutable(ctx context.Context, executable, endpoint string, arguments []string, input []byte, timeout time.Duration) (ADBExecResult, error) {
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	startedAt := time.Now()
	resolvedEndpoint, err := connectADB(commandCtx, executable, endpoint)
	if err != nil {
		return ADBExecResult{}, err
	}
	return runADBDeviceCommand(commandCtx, executable, resolvedEndpoint, arguments, input, timeout, startedAt)
}

// ExecuteADBTCP runs one device command on a classic network ADB target
// (explicit host:port, no pairing, no mDNS discovery).
func ExecuteADBTCP(ctx context.Context, endpoint string, arguments []string, input []byte, timeout time.Duration) (ADBExecResult, error) {
	if len(arguments) == 0 {
		return ADBExecResult{}, fmt.Errorf("ADB command arguments are required")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > maxADBExecTimeout {
		timeout = maxADBExecTimeout
	}
	executable, err := resolveADBExecutable()
	if err != nil {
		return ADBExecResult{}, err
	}
	return executeADBTCPWithExecutable(ctx, executable, endpoint, arguments, input, timeout)
}

func executeADBTCPWithExecutable(ctx context.Context, executable, endpoint string, arguments []string, input []byte, timeout time.Duration) (ADBExecResult, error) {
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	startedAt := time.Now()
	target, err := connectADBDirect(commandCtx, executable, endpoint)
	if err != nil {
		return ADBExecResult{}, err
	}
	return runADBDeviceCommand(commandCtx, executable, target, arguments, input, timeout, startedAt)
}

// runADBDeviceCommand runs one device command pinned with -s to an already
// verified target: a wireless host:port after connect, or a USB serial.
func runADBDeviceCommand(commandCtx context.Context, executable, target string, arguments []string, input []byte, timeout time.Duration, startedAt time.Time) (ADBExecResult, error) {
	commandArgs := append([]string{"-s", target}, arguments...)
	command := exec.CommandContext(commandCtx, executable, commandArgs...)
	command.Stdin = bytes.NewReader(input)
	stdout := &limitedADBWriter{limit: MaxADBExecOutputBytes}
	stderr := &limitedADBWriter{limit: MaxADBExecOutputBytes}
	command.Stdout = stdout
	command.Stderr = stderr
	configureADBCommand(command)
	err := command.Run()
	result := ADBExecResult{
		Endpoint: target,
		ExitCode: 0,
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.Bytes(),
		Duration: time.Since(startedAt),
	}
	if stdout.overflow || stderr.overflow {
		return ADBExecResult{}, ErrADBOutputTooLarge
	}
	if errors.Is(commandCtx.Err(), context.DeadlineExceeded) {
		return ADBExecResult{}, fmt.Errorf("ADB command timed out after %s", timeout)
	}
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			result.ExitCode = exitError.ExitCode()
			return result, nil
		}
		return ADBExecResult{}, fmt.Errorf("execute ADB command: %w", err)
	}
	return result, nil
}

type limitedADBWriter struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
}

func (writer *limitedADBWriter) Write(data []byte) (int, error) {
	remaining := writer.limit - writer.buffer.Len()
	if remaining > 0 {
		count := len(data)
		if count > remaining {
			count = remaining
		}
		_, _ = writer.buffer.Write(data[:count])
	}
	if len(data) > remaining {
		writer.overflow = true
	}
	return len(data), nil
}

func (writer *limitedADBWriter) Bytes() []byte {
	return append([]byte(nil), writer.buffer.Bytes()...)
}

func PairADB(ctx context.Context, endpoint, pairingCode string) (string, error) {
	pairingCode = strings.TrimSpace(pairingCode)
	if len(pairingCode) != 6 {
		return "", fmt.Errorf("ADB pairing code must contain 6 digits")
	}
	for _, character := range pairingCode {
		if character < '0' || character > '9' {
			return "", fmt.Errorf("ADB pairing code must contain 6 digits")
		}
	}
	executable, err := resolveADBExecutable()
	if err != nil {
		return "", err
	}
	return pairADBWithExecutable(ctx, executable, endpoint, pairingCode)
}

func pairADBWithExecutable(ctx context.Context, executable, endpoint, pairingCode string) (string, error) {
	pairCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	command := exec.CommandContext(pairCtx, executable, "pair", endpoint)
	command.Stdin = strings.NewReader(pairingCode + "\n")
	configureADBCommand(command)
	output, err := command.CombinedOutput()
	message := redactADBPairingCode(strings.TrimSpace(string(output)), pairingCode)
	if err != nil {
		return "", fmt.Errorf("adb pair %s: %s", endpoint, adbFailure(message, err))
	}
	lower := strings.ToLower(message)
	if strings.Contains(lower, "failed") || strings.Contains(lower, "error") {
		return "", fmt.Errorf("adb pair %s: %s", endpoint, message)
	}
	return message, nil
}

func redactADBPairingCode(message, pairingCode string) string {
	if pairingCode == "" {
		return message
	}
	message = strings.ReplaceAll(message, pairingCode, "<pairing-code>")
	if len(message) > 8192 {
		message = message[:8192]
	}
	return message
}

func openADBTerminal(ctx context.Context, endpoint string) (io.ReadWriteCloser, error) {
	executable, err := resolveADBExecutable()
	if err != nil {
		return nil, err
	}
	// Must outlast the authorization wait, or the deadline would cut the window
	// in which the operator can confirm the prompt.
	connectCtx, cancel := context.WithTimeout(ctx, adbAuthorizeWait+15*time.Second)
	defer cancel()
	resolvedEndpoint, err := connectADB(connectCtx, executable, endpoint)
	if err != nil {
		return nil, err
	}
	return startADBShell(executable, resolvedEndpoint, resolvedEndpoint)
}

func openADBTCPTerminal(ctx context.Context, endpoint string) (io.ReadWriteCloser, error) {
	executable, err := resolveADBExecutable()
	if err != nil {
		return nil, err
	}
	return openADBTCPTerminalWithExecutable(ctx, executable, endpoint)
}

func openADBTCPTerminalWithExecutable(ctx context.Context, executable, endpoint string) (io.ReadWriteCloser, error) {
	connectCtx, cancel := context.WithTimeout(ctx, adbAuthorizeWait+15*time.Second)
	defer cancel()
	target, err := connectADBDirect(connectCtx, executable, endpoint)
	if err != nil {
		return nil, err
	}
	return startADBShell(executable, target, target)
}

// startADBShell opens an interactive shell pinned with -s to a verified target.
// display is what the terminal reports as its endpoint.
func startADBShell(executable, target, display string) (io.ReadWriteCloser, error) {
	command := exec.Command(executable, "-s", target, "shell", "-t", "-t")
	configureADBCommand(command)
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open adb shell input: %w", err)
	}
	terminalOutput, writer := io.Pipe()
	command.Stdout = writer
	command.Stderr = writer
	if err := command.Start(); err != nil {
		_ = stdin.Close()
		_ = writer.Close()
		_ = terminalOutput.Close()
		return nil, fmt.Errorf("start adb shell: %w", err)
	}
	terminal := &adbTerminal{
		command:  command,
		stdin:    stdin,
		output:   terminalOutput,
		writer:   writer,
		done:     make(chan struct{}),
		endpoint: display,
	}
	go func() {
		waitErr := command.Wait()
		if waitErr != nil {
			_ = writer.CloseWithError(fmt.Errorf("adb shell: %w", waitErr))
		} else {
			_ = writer.Close()
		}
		close(terminal.done)
	}()
	return terminal, nil
}

// connectADB is the Android wireless-debugging path: mDNS may correct the
// connection port, and an unauthorized device gets one adb server restart.
func connectADB(ctx context.Context, executable, endpoint string) (string, error) {
	resolvedEndpoint, err := resolveADBMdnsEndpoint(ctx, executable, endpoint)
	if err != nil {
		return "", err
	}
	return connectADBEndpoint(ctx, executable, resolvedEndpoint, true)
}

// connectADBDirect is classic network ADB: the configured host:port is used
// exactly as is. No mDNS lookup can swap it for another port or device, no
// pairing is attempted, and the shared adb server is never restarted.
func connectADBDirect(ctx context.Context, executable, endpoint string) (string, error) {
	if _, _, err := net.SplitHostPort(endpoint); err != nil {
		return "", fmt.Errorf("ADB 网络直连地址无效：%s", endpoint)
	}
	return connectADBEndpoint(ctx, executable, endpoint, false)
}

func connectADBEndpoint(ctx context.Context, executable, resolvedEndpoint string, restartOnUnauthorized bool) (string, error) {
	if err := dialADB(ctx, executable, resolvedEndpoint); err != nil {
		return "", err
	}
	state, err := waitForADBAuthorization(ctx, executable, resolvedEndpoint, adbAuthorizeWait)
	if err != nil {
		return "", err
	}
	if state == "unauthorized" && restartOnUnauthorized {
		// Android re-prompts only for a fresh server session: once a key was
		// denied (or the stored key changed) the dialog stays away until the
		// daemon restarts. A TV that "never shows the prompt" is almost always
		// this case, so restart the server and give it one more window instead
		// of sending the operator to the TV's developer options immediately.
		restartADBServer(ctx, executable)
		if err := dialADB(ctx, executable, resolvedEndpoint); err != nil {
			return "", err
		}
		state, err = waitForADBAuthorization(ctx, executable, resolvedEndpoint, adbAuthorizeWait)
		if err != nil {
			return "", err
		}
	}
	switch state {
	case "", "device":
		return resolvedEndpoint, nil
	case "offline":
		return "", fmt.Errorf("设备处于离线状态（%s）：请在设备上重新确认授权，或关闭再打开该设备的网络调试后重试。", resolvedEndpoint)
	case "unauthorized":
		if !restartOnUnauthorized {
			return "", fmt.Errorf("设备未授权（%s）：请在设备上确认「允许 USB 调试」弹窗（建议勾选一律允许）后重试；若始终不弹窗，请在设备开发者选项里「撤销 USB 调试授权」后重新开启网络 ADB。", resolvedEndpoint)
		}
		return "", fmt.Errorf("设备未授权（%s）：请在电视/手机上确认「允许 USB 调试」弹窗（建议勾选一律允许）。已自动重启 ADB 服务重试仍未授权；若电视始终不弹窗，请在电视开发者选项里「撤销 USB 调试授权」，或在电视上关闭再打开 ADB 调试后重试。", resolvedEndpoint)
	default:
		return "", fmt.Errorf("ADB 设备状态异常（%s）：%s", resolvedEndpoint, state)
	}
}

// dialADB runs `adb connect` and rejects the outputs that mean the socket never
// opened. A device that is merely unauthorized still reports success here.
func dialADB(ctx context.Context, executable, endpoint string) error {
	connect := exec.CommandContext(ctx, executable, "connect", endpoint)
	configureADBCommand(connect)
	output, err := connect.CombinedOutput()
	message := strings.TrimSpace(string(output))
	if err != nil {
		return fmt.Errorf("adb connect %s: %s", endpoint, adbFailure(message, err))
	}
	lower := strings.ToLower(message)
	if strings.Contains(lower, "failed to connect") || strings.Contains(lower, "cannot connect") {
		return fmt.Errorf("adb connect %s: %s", endpoint, message)
	}
	return nil
}

// waitForADBAuthorization polls the device state until it is usable, the window
// closes, or the state cannot be read at all. It returns the last state seen.
func waitForADBAuthorization(ctx context.Context, executable, endpoint string, wait time.Duration) (string, error) {
	deadline := time.Now().Add(wait)
	for {
		state, stateErr := adbDeviceState(ctx, executable, endpoint)
		if stateErr != nil {
			// No usable state on this adb build: keep the old behaviour and let
			// the shell report whatever is really wrong, instead of stalling.
			return "", nil
		}
		switch state {
		case "", "device", "offline":
			return state, nil
		case "unauthorized":
			if time.Now().After(deadline) {
				return state, nil
			}
		default:
			return state, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(adbAuthorizePollInterval):
		}
	}
}

// restartADBServer drops the daemon so the next dial is a fresh session, which
// is what makes Android show its authorization dialog again.
func restartADBServer(ctx context.Context, executable string) {
	restartCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(restartCtx, executable, "kill-server")
	configureADBCommand(command)
	_ = command.Run()
}

// Authorization is confirmed by a human tapping a dialog on the device, so give
// them a window before declaring the connection unusable, and one more window
// after restarting the daemon. Tests shrink these.
var (
	adbAuthorizeWait         = 20 * time.Second
	adbAuthorizePollInterval = 700 * time.Millisecond
)

// adbDeviceState reports "device", "unauthorized", "offline" or "" when the
// state cannot be read. A failure here must not block a working connection.
func adbDeviceState(ctx context.Context, executable, endpoint string) (string, error) {
	stateCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	command := exec.CommandContext(stateCtx, executable, "-s", endpoint, "get-state")
	configureADBCommand(command)
	output, err := command.CombinedOutput()
	if err != nil {
		message := strings.ToLower(strings.TrimSpace(string(output)))
		// Older adb prints the state on stderr and exits non-zero.
		for _, state := range []string{"unauthorized", "offline", "device"} {
			if strings.Contains(message, state) {
				return state, nil
			}
		}
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func resolveADBMdnsEndpoint(ctx context.Context, executable, configuredEndpoint string) (string, error) {
	configuredHost, _, err := net.SplitHostPort(configuredEndpoint)
	if err != nil {
		return configuredEndpoint, nil
	}
	discoveryCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	command := exec.CommandContext(discoveryCtx, executable, "mdns", "services")
	configureADBCommand(command)
	output, commandErr := command.CombinedOutput()
	if commandErr != nil {
		return configuredEndpoint, nil
	}
	matches := map[string]bool{}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		serviceType := fields[len(fields)-2]
		if serviceType != "_adb-tls-connect._tcp" && serviceType != "_adb._tcp" {
			continue
		}
		endpoint := fields[len(fields)-1]
		host, _, splitErr := net.SplitHostPort(endpoint)
		if splitErr == nil && strings.EqualFold(host, configuredHost) {
			matches[endpoint] = true
		}
	}
	if matches[configuredEndpoint] || len(matches) == 0 {
		return configuredEndpoint, nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("multiple ADB mDNS services found for %s; review the hardware endpoint", configuredHost)
	}
	for endpoint := range matches {
		return endpoint, nil
	}
	return configuredEndpoint, nil
}

func (terminal *adbTerminal) ResolvedEndpoint() string {
	return terminal.endpoint
}

func resolveADBExecutable() (string, error) {
	configured := strings.Trim(strings.TrimSpace(os.Getenv(adbExecutableEnvironment)), `"`)
	if configured != "" {
		if path, err := exec.LookPath(configured); err == nil {
			return path, nil
		}
		return "", fmt.Errorf("configured ADB executable is unavailable: %s", configured)
	}
	candidates := []string{"adb"}
	name := "adb"
	if runtime.GOOS == "windows" {
		name = "adb.exe"
	}
	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if localAppData != "" {
		candidates = append(candidates, filepath.Join(localAppData, "Microsoft", "WinGet", "Links", name))
		packageMatches, _ := filepath.Glob(filepath.Join(
			localAppData, "Microsoft", "WinGet", "Packages",
			"Google.PlatformTools_*", "platform-tools", name,
		))
		sort.Strings(packageMatches)
		candidates = append(candidates, packageMatches...)
	}
	for _, root := range []string{
		os.Getenv("ANDROID_HOME"),
		os.Getenv("ANDROID_SDK_ROOT"),
		filepath.Join(localAppData, "Android", "Sdk"),
	} {
		if strings.TrimSpace(root) != "" {
			candidates = append(candidates, filepath.Join(root, "platform-tools", name))
		}
	}
	for _, candidate := range candidates {
		path, err := exec.LookPath(candidate)
		if err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("ADB executable not found; install Android Platform Tools or set %s", adbExecutableEnvironment)
}

func adbFailure(message string, err error) string {
	if message != "" {
		return message
	}
	return err.Error()
}

func (terminal *adbTerminal) Read(buffer []byte) (int, error) {
	return terminal.output.Read(buffer)
}

func (terminal *adbTerminal) Write(data []byte) (int, error) {
	return terminal.stdin.Write(data)
}

func (terminal *adbTerminal) Close() error {
	var result error
	terminal.once.Do(func() {
		if err := terminal.stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			result = err
		}
		if terminal.command.Process != nil {
			_ = terminal.command.Process.Kill()
		}
		select {
		case <-terminal.done:
		case <-time.After(2 * time.Second):
			if result == nil {
				result = errors.New("timed out stopping adb shell")
			}
		}
		_ = terminal.writer.Close()
		_ = terminal.output.Close()
	})
	return result
}

// ADB connection forms accepted by StreamADB.
const (
	ADBStreamUSB      = "usb"
	ADBStreamTCP      = "tcp"
	ADBStreamWireless = "wireless"
)

// ErrADBStreamTimeout means the streamed command hit its deadline.
var ErrADBStreamTimeout = errors.New("ADB command timed out")

// StreamADB runs one device command pinned to the bound target and copies
// its stdout to the writer as it arrives, so large outputs (screenshots,
// pulled files) never sit in a host buffer or temporary file. A writer error
// stops the command. stderr is kept (bounded) for diagnostics.
func StreamADB(ctx context.Context, connection, target string, arguments []string, stdout io.Writer, timeout time.Duration) (ADBExecResult, error) {
	return StreamADBInput(ctx, connection, target, arguments, nil, stdout, timeout)
}

// StreamADBInput runs one device command pinned to the bound target with
// optional streaming stdin and stdout. Large files stream directly without
// buffering on the host.
func StreamADBInput(ctx context.Context, connection, target string, arguments []string, stdin io.Reader, stdout io.Writer, timeout time.Duration) (ADBExecResult, error) {
	if len(arguments) == 0 {
		return ADBExecResult{}, fmt.Errorf("ADB command arguments are required")
	}
	executable, err := resolveADBExecutable()
	if err != nil {
		return ADBExecResult{}, err
	}
	return streamADBWithIO(ctx, executable, connection, target, arguments, stdin, stdout, timeout)
}

func streamADBWithExecutable(ctx context.Context, executable, connection, target string, arguments []string, stdout io.Writer, timeout time.Duration) (ADBExecResult, error) {
	return streamADBWithIO(ctx, executable, connection, target, arguments, nil, stdout, timeout)
}

func streamADBWithIO(ctx context.Context, executable, connection, target string, arguments []string, stdin io.Reader, stdout io.Writer, timeout time.Duration) (ADBExecResult, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > maxADBStreamTimeout {
		timeout = maxADBStreamTimeout
	}
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	startedAt := time.Now()
	resolved := target
	var err error
	switch connection {
	case ADBStreamUSB:
		if !domain.ValidADBUSBSerial(target) {
			return ADBExecResult{}, fmt.Errorf("USB 设备序列号无效")
		}
		err = ensureADBUSBDevice(commandCtx, executable, target)
	case ADBStreamTCP:
		resolved, err = connectADBDirect(commandCtx, executable, target)
	default:
		resolved, err = connectADB(commandCtx, executable, target)
	}
	if err != nil {
		if errors.Is(commandCtx.Err(), context.DeadlineExceeded) {
			return ADBExecResult{}, ErrADBStreamTimeout
		}
		return ADBExecResult{}, err
	}
	runCtx, stop := context.WithCancel(commandCtx)
	defer stop()
	var output *stopOnErrorWriter
	stderr := &limitedADBWriter{limit: 64 << 10}
	command := exec.CommandContext(runCtx, executable, append([]string{"-s", resolved}, arguments...)...)
	if stdin != nil {
		command.Stdin = stdin
	}
	if stdout != nil {
		output = &stopOnErrorWriter{writer: stdout, stop: stop}
		command.Stdout = output
	} else {
		command.Stdout = io.Discard
	}
	command.Stderr = stderr
	configureADBCommand(command)
	runErr := command.Run()
	result := ADBExecResult{Endpoint: resolved, Stderr: stderr.Bytes(), Duration: time.Since(startedAt)}
	if output != nil && output.err != nil {
		return result, output.err
	}
	if errors.Is(commandCtx.Err(), context.DeadlineExceeded) {
		return result, ErrADBStreamTimeout
	}
	if runErr != nil {
		var exitError *exec.ExitError
		if errors.As(runErr, &exitError) {
			result.ExitCode = exitError.ExitCode()
			return result, nil
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, fmt.Errorf("execute ADB command: %w", runErr)
	}
	return result, nil
}

const maxADBStreamTimeout = 10 * time.Minute

type stopOnErrorWriter struct {
	writer io.Writer
	stop   context.CancelFunc
	err    error
}

func (writer *stopOnErrorWriter) Write(data []byte) (int, error) {
	if writer.err != nil {
		return 0, writer.err
	}
	count, err := writer.writer.Write(data)
	if err == nil && count < len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		writer.err = err
		writer.stop()
	}
	return count, err
}
