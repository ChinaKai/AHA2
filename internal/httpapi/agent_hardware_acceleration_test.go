package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
	"github.com/ChinaKai/AHA2/internal/workspace"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestHardwareTerminalReadWaitForEarlyMatchTimeoutZeroTXAndCancel(t *testing.T) {
	f := newHardwareAuthorizationFixture(t, false)
	// Connect via Owner Web so we can also test read-only binding without changing the transport.
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, f.server.URL)
	base := f.server.URL + "/api/v1/tasks/" + f.task.ID + "/hardware/board"
	// Clear credentials so Connect does not auto-login or transmit bytes.
	boardNoCred := f.board
	boardNoCred.Username = ""
	boardNoCred.CredentialRef = ""
	boardNoCred.PasswordConfigured = false
	if err := f.h.database.UpsertHardwareResource(f.h.ctx, boardNoCred); err != nil {
		t.Fatal(err)
	}
	resp := requestJSON(t, client, http.MethodPost, base+"/connect", map[string]any{}, csrf)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner connect status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	conn := f.connection(t)

	// Record every single byte written to the transport (must remain 0 for all wait_for reads).
	var txBytes atomic.Int64
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				txBytes.Add(int64(n))
			}
			if err != nil {
				return
			}
		}
	}()

	initial := decodeToolJSON(t, f.mcp(t, "hardware_terminal_read", map[string]any{"hardware_id": "board"}))
	if initial["matched"] != nil || initial["timed_out"] != nil {
		t.Fatalf("non-wait read should omit matched/timed_out: %v", initial)
	}
	cursor := int64(initial["next_after"].(float64))

	// 1. Substring wait_for hits early across split chunks with zero TX.
	go func() {
		time.Sleep(60 * time.Millisecond)
		_, _ = conn.Write([]byte("U-Boot 2026\r\nHit any "))
		time.Sleep(60 * time.Millisecond)
		_, _ = conn.Write([]byte("key to stop autoboot\r\n"))
	}()
	started := time.Now()
	hit := decodeToolJSON(t, f.mcp(t, "hardware_terminal_read", map[string]any{
		"hardware_id": "board", "after": cursor, "wait_for": "stop autoboot", "timeout_seconds": 10,
	}))
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("wait_for did not return early: %s", elapsed)
	}
	if hit["matched"] != true || hit["timed_out"] != false {
		t.Fatalf("wait_for hit=%v", hit)
	}
	nextCursor := int64(hit["next_after"].(float64))
	if nextCursor <= cursor || !strings.Contains(fmt.Sprint(hit["items"]), "stop autoboot") {
		t.Fatalf("wait_for cursor/items=%v", hit)
	}
	if txBytes.Load() != 0 {
		t.Fatalf("wait_for transmitted %d bytes, want 0", txBytes.Load())
	}

	// 2. Regex wait_for works on a read_only device and hits early with zero TX.
	boardRO := boardNoCred
	boardRO.Access = domain.HardwareAccessReadOnly
	if err := f.h.database.UpsertHardwareResource(f.h.ctx, boardRO); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(60 * time.Millisecond)
		_, _ = conn.Write([]byte("kernel: init ready pid=4281\r\n"))
	}()
	started = time.Now()
	rxHit := decodeToolJSON(t, f.mcp(t, "hardware_terminal_read", map[string]any{
		"hardware_id": "board", "after": nextCursor, "wait_for": `ready pid=[0-9]+`, "wait_regex": true, "timeout_seconds": 10,
	}))
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("wait_regex did not return early: %s", elapsed)
	}
	if rxHit["matched"] != true || rxHit["timed_out"] != false || !strings.Contains(fmt.Sprint(rxHit["items"]), "pid=4281") {
		t.Fatalf("wait_regex hit=%v", rxHit)
	}
	nextCursor = int64(rxHit["next_after"].(float64))
	if txBytes.Load() != 0 {
		t.Fatalf("read_only wait_regex transmitted %d bytes, want 0", txBytes.Load())
	}

	// 3. Timeout returns matched=false, timed_out=true with accumulated output and zero TX.
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = conn.Write([]byte("boot progress 50%\r\n"))
	}()
	missed := decodeToolJSON(t, f.mcp(t, "hardware_terminal_read", map[string]any{
		"hardware_id": "board", "after": nextCursor, "wait_for": "NEVER_ARRIVES", "timeout_seconds": 1,
	}))
	if missed["matched"] != false || missed["timed_out"] != true || !strings.Contains(fmt.Sprint(missed["items"]), "boot progress 50%") {
		t.Fatalf("wait timeout=%v", missed)
	}
	if int64(missed["next_after"].(float64)) <= nextCursor {
		t.Fatalf("timeout did not advance next_after: %v", missed)
	}
	if txBytes.Load() != 0 {
		t.Fatalf("timeout wait transmitted %d bytes, want 0", txBytes.Load())
	}

	// 4. Context cancellation aborts wait promptly without leaking until timeout_seconds.
	reqCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 99, "method": "tools/call",
		"params": map[string]any{"name": "hardware_terminal_read", "arguments": map[string]any{
			"hardware_id": "board", "after": int64(missed["next_after"].(float64)), "wait_for": "STILL_NEVER", "timeout_seconds": 30,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, f.server.URL+"/api/v1/agent/hardware/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	started = time.Now()
	_, err = (&http.Client{}).Do(req)
	if !errors.Is(err, context.Canceled) || time.Since(started) > 2*time.Second {
		t.Fatalf("cancelled wait err=%v after %s", err, time.Since(started))
	}
	if txBytes.Load() != 0 {
		t.Fatalf("cancelled wait transmitted %d bytes, want 0", txBytes.Load())
	}

	// 5. Validation checks.
	for _, invalid := range []map[string]any{
		{"hardware_id": "board", "wait_regex": true},
		{"hardware_id": "board", "wait_for": "(", "wait_regex": true},
		{"hardware_id": "board", "wait_for": "ok", "timeout_seconds": 61},
		{"hardware_id": "board", "timeout_seconds": 5},
		{"hardware_id": "board", "encoding": "hex", "wait_for": "ok"},
	} {
		if result := f.mcp(t, "hardware_terminal_read", invalid); !result.IsError {
			t.Fatalf("invalid wait args accepted: %v", invalid)
		}
	}
}

// serveLoginAndShell handles a mock login prompt (immediate or after wakeup)
// followed by fakeShell commands. If rejectAuth is true it responds with
// "Login incorrect" and tracks how many login attempts arrived.
func serveLoginAndShell(t *testing.T, conn net.Conn, user, pass string, needWakeup, rejectAuth bool, loginAttempts *atomic.Int32, execAttempts *atomic.Int32) {
	t.Helper()
	go func() {
		reader := bufio.NewReader(conn)
		if needWakeup {
			if _, err := reader.ReadString('\n'); err != nil {
				return
			}
		}
		if _, err := conn.Write([]byte("board login: ")); err != nil {
			return
		}
		gotUser, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if _, err := conn.Write([]byte("Password: ")); err != nil {
			return
		}
		gotPass, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if loginAttempts != nil {
			loginAttempts.Add(1)
		}
		if rejectAuth || strings.TrimSpace(gotUser) != user || strings.TrimSpace(gotPass) != pass {
			_, _ = conn.Write([]byte("\r\nLogin incorrect\r\nboard login: "))
			// Keep draining so we notice if any exec command is erroneously sent.
			for {
				line, readErr := reader.ReadString('\n')
				if readErr != nil {
					return
				}
				if strings.Contains(line, "__AHA_X") && execAttempts != nil {
					execAttempts.Add(1)
				}
			}
		}
		if _, err := conn.Write([]byte("\r\nroot@board:~# ")); err != nil {
			return
		}
		// Hand off to interactive marker shell.
		command := regexp.MustCompile(`^echo "__AHA_X""([0-9a-f]+)_B"; eval '((?:[^']|'\\'')*)'; echo "__AHA_X""([0-9a-f]+)_E:\$\?_"$`)
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			reply := line + "\r\n"
			if match := command.FindStringSubmatch(line); match != nil {
				if execAttempts != nil {
					execAttempts.Add(1)
				}
				nonce, body := match[1], strings.ReplaceAll(match[2], `'\''`, `'`)
				end := "__AHA_X" + nonce + "_E:"
				reply += "__AHA_X" + nonce + "_B\r\n"
				switch body {
				case "uname -a":
					reply += "Linux fixture 6.1\r\n" + end + "0_\r\n$ "
				case "false":
					reply += end + "1_\r\n$ "
				case "echo 'quoted' ;":
					reply += "quoted\r\n" + end + "0_\r\n$ "
				case "hang":
					reply += "partial output\r\n"
				case "noisy":
					for i := 1; i <= 25; i++ {
						if i == 5 || i == 15 || i == 24 {
							reply += fmt.Sprintf("ERROR ERR-%02d line %d\r\n", i, i)
						} else {
							reply += fmt.Sprintf("INFO line %d\r\n", i)
						}
					}
					reply += end + "0_\r\n$ "
				default:
					reply += "ran:" + body + "\r\n" + end + "0_\r\n$ "
				}
			}
			if _, writeErr := conn.Write([]byte(reply)); writeErr != nil {
				return
			}
		}
	}()
}

func TestHardwareConnectLoginAndExecAutoConnect(t *testing.T) {
	// 1. hardware_connect(login: true) connects and authenticates in one call (immediate banner).
	f := newHardwareAuthorizationFixture(t, false)
	go func() {
		conn := f.connection(t)
		serveLoginAndShell(t, conn, "fixture-user", f.secret, false, false, nil, nil)
	}()
	connected := decodeToolJSON(t, f.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board", "login": true, "timeout_seconds": 5}))
	if connected["connected"] != true || connected["authenticated"] != true || connected["login_status"] != "authenticated" {
		t.Fatalf("connect(login:true)=%v", connected)
	}
	if connected["next_after"].(float64) < 1 || strings.Contains(fmt.Sprint(connected), f.secret) {
		t.Fatalf("connect(login:true) cursor or leak=%v", connected)
	}

	// 2. Disconnect, then hardware_connect(login: true) wakes up a silent console.
	if res := f.mcp(t, "hardware_disconnect", map[string]any{"hardware_id": "board"}); res.IsError {
		t.Fatalf("disconnect=%#v", res)
	}
	go func() {
		conn := f.connection(t)
		serveLoginAndShell(t, conn, "fixture-user", f.secret, true, false, nil, nil)
	}()
	woken := decodeToolJSON(t, f.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board", "login": true, "timeout_seconds": 5}))
	if woken["connected"] != true || woken["authenticated"] != true || woken["login_status"] != "authenticated" {
		t.Fatalf("connect(login:true) wakeup=%v", woken)
	}

	// 3. Disconnect, then hardware_exec(auto_connect: true) connects, logs in, and runs command in one shot.
	if res := f.mcp(t, "hardware_disconnect", map[string]any{"hardware_id": "board"}); res.IsError {
		t.Fatalf("disconnect=%#v", res)
	}
	go func() {
		conn := f.connection(t)
		serveLoginAndShell(t, conn, "fixture-user", f.secret, false, false, nil, nil)
	}()
	execOneShot := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "command": "uname -a", "auto_connect": true, "timeout_seconds": 5,
	}))
	if execOneShot["completed"] != true || execOneShot["exit_code"] != float64(0) || execOneShot["output"] != "Linux fixture 6.1" {
		t.Fatalf("exec(auto_connect:true)=%v", execOneShot)
	}

	// 4. hardware_exec(auto_connect: true) on auth failure fails fast, does NOT retry in a loop, does NOT run command, and leaks no secret.
	if res := f.mcp(t, "hardware_disconnect", map[string]any{"hardware_id": "board"}); res.IsError {
		t.Fatalf("disconnect=%#v", res)
	}
	var loginAttempts, execAttempts atomic.Int32
	go func() {
		conn := f.connection(t)
		serveLoginAndShell(t, conn, "fixture-user", f.secret, false, true, &loginAttempts, &execAttempts)
	}()
	authFail := f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "command": "uname -a", "auto_connect": true, "timeout_seconds": 5,
	})
	if !authFail.IsError || !strings.Contains(authFail.Text, "hardware_login_failed") || strings.Contains(authFail.Text, f.secret) {
		t.Fatalf("auth fail=%#v", authFail)
	}
	if loginAttempts.Load() != 1 || execAttempts.Load() != 0 {
		t.Fatalf("loginAttempts=%d execAttempts=%d want 1 and 0", loginAttempts.Load(), execAttempts.Load())
	}

	// 5. Read-only resource rejects hardware_connect(login: true) (both Agent & Owner Web) and hardware_exec(auto_connect: true).
	if res := f.mcp(t, "hardware_disconnect", map[string]any{"hardware_id": "board"}); res.IsError {
		t.Fatalf("disconnect=%#v", res)
	}
	ro := f.board
	ro.Access = domain.HardwareAccessReadOnly
	if err := f.h.database.UpsertHardwareResource(f.h.ctx, ro); err != nil {
		t.Fatal(err)
	}
	beforeAccepts := f.accepts.Load()
	if res := f.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board", "login": true}); res.Status != http.StatusForbidden {
		t.Fatalf("read-only agent connect(login:true)=%#v", res)
	}
	if res := f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "uname -a", "auto_connect": true}); res.Status != http.StatusForbidden {
		t.Fatalf("read-only agent exec(auto_connect:true)=%#v", res)
	}
	jar, _ := cookiejar.New(nil)
	ownerClient := &http.Client{Jar: jar}
	csrf := registerOwner(t, ownerClient, f.server.URL)
	ownerResp := requestJSON(t, ownerClient, http.MethodPost, f.server.URL+"/api/v1/tasks/"+f.task.ID+"/hardware/board/connect", map[string]any{"login": true}, csrf)
	ownerResp.Body.Close()
	if ownerResp.StatusCode != http.StatusForbidden {
		t.Fatalf("owner read-only connect(login:true) status=%d want 403", ownerResp.StatusCode)
	}
	if f.accepts.Load() != beforeAccepts {
		t.Fatal("read-only connect/exec opened a transport")
	}

	// 6. Unknown SSH host key rejects hardware_connect(login: true) and hardware_exec(auto_connect: true) without leaking credentials.
	m := newMaterializeFixture(t, 4096)
	host, port := serveMaterializeSSH(t, m.device, "ssh-"+m.secret)
	// Point HOME to an empty known_hosts so host key is untrusted.
	untrustedHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(untrustedHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(untrustedHome, ".ssh", "known_hosts"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", untrustedHome)
	now := time.Now().UTC()
	sshRes := domain.HardwareResource{
		ID: domain.NewID("resource"), Description: "Untrusted SSH", Mode: domain.HardwareModeNetwork,
		Network:  domain.HardwareNetworkConfig{Host: host, Port: port, Protocol: domain.HardwareProtocolSSH, SSHAuth: domain.HardwareSSHAuthPassword},
		Username: "root", CredentialRef: "fixture/ssh", PasswordConfigured: true, Access: domain.HardwareAccessReadWrite, CreatedAt: now, UpdatedAt: now,
	}
	if err := m.h.database.UpsertHardwareResource(m.h.ctx, sshRes); err != nil {
		t.Fatal(err)
	}
	if err := m.h.database.ReplaceTaskHardwareBindings(m.h.ctx, m.task.ID, []domain.TaskHardwareBinding{
		{TaskID: m.task.ID, ID: "router", ResourceID: sshRes.ID},
	}); err != nil {
		t.Fatal(err)
	}
	sshConnFail := m.mcpOn(t, "hardware_connect", map[string]any{"hardware_id": "router", "login": true})
	if !sshConnFail.IsError || !strings.Contains(sshConnFail.Text, "ssh_host_key_unknown") || strings.Contains(sshConnFail.Text, m.secret) {
		t.Fatalf("untrusted SSH connect(login:true)=%#v", sshConnFail)
	}
	sshExecFail := m.mcpOn(t, "hardware_exec", map[string]any{"hardware_id": "router", "command": "uname -a", "auto_connect": true})
	if !sshExecFail.IsError || !strings.Contains(sshExecFail.Text, "ssh_host_key_unknown") || strings.Contains(sshExecFail.Text, m.secret) {
		t.Fatalf("untrusted SSH exec(auto_connect:true)=%#v", sshExecFail)
	}
}

func TestHardwareExecBatchCommandsStopOnErrorAndOutputFiltering(t *testing.T) {
	f := newHardwareAuthorizationFixture(t, false)
	var execAttempts atomic.Int32
	go func() {
		conn := f.connection(t)
		serveLoginAndShell(t, conn, "fixture-user", f.secret, false, false, nil, &execAttempts)
	}()
	if res := f.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board", "login": true}); res.IsError {
		t.Fatalf("connect=%#v", res)
	}

	// 1. Batch commands all succeed.
	batchOK := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "commands": []string{"uname -a", "echo 'quoted' ;"},
	}))
	results := batchOK["results"].([]any)
	if batchOK["completed"] != true || batchOK["timed_out"] != false || batchOK["stopped_early"] != false ||
		batchOK["completed_commands"] != float64(2) || len(results) != 2 {
		t.Fatalf("batch ok=%v", batchOK)
	}
	r0, r1 := results[0].(map[string]any), results[1].(map[string]any)
	if r0["command"] != "uname -a" || r0["output"] != "Linux fixture 6.1" || r0["exit_code"] != float64(0) ||
		r1["command"] != "echo 'quoted' ;" || r1["output"] != "quoted" || r1["exit_code"] != float64(0) {
		t.Fatalf("batch results=%v", results)
	}

	// 2. stop_on_error: false continues past non-zero exit code.
	cont := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "commands": []string{"uname -a", "false", "echo 'quoted' ;"}, "stop_on_error": false,
	}))
	contResults := cont["results"].([]any)
	if len(contResults) != 3 || cont["completed_commands"] != float64(3) || cont["stopped_early"] != false ||
		contResults[1].(map[string]any)["exit_code"] != float64(1) || contResults[2].(map[string]any)["output"] != "quoted" {
		t.Fatalf("stop_on_error=false=%v", cont)
	}

	// 3. stop_on_error: true stops immediately on non-zero exit code; 3rd command never runs.
	beforeCount := execAttempts.Load()
	stopped := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "commands": []string{"uname -a", "false", "echo 'quoted' ;"}, "stop_on_error": true,
	}))
	stopResults := stopped["results"].([]any)
	if len(stopResults) != 2 || stopped["completed_commands"] != float64(2) || stopped["stopped_early"] != true ||
		execAttempts.Load()-beforeCount != 2 {
		t.Fatalf("stop_on_error=true=%v delta=%d", stopped, execAttempts.Load()-beforeCount)
	}

	// 4. stop_on_error: true stops immediately on timeout.
	beforeCount = execAttempts.Load()
	timed := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "commands": []string{"uname -a", "hang", "echo 'quoted' ;"}, "stop_on_error": true, "timeout_seconds": 1,
	}))
	timedResults := timed["results"].([]any)
	if len(timedResults) != 2 || timed["completed_commands"] != float64(1) || timed["timed_out"] != true || timed["stopped_early"] != true ||
		timedResults[1].(map[string]any)["timed_out"] != true || timedResults[1].(map[string]any)["exit_code"] != nil ||
		execAttempts.Load()-beforeCount != 2 {
		t.Fatalf("stop_on_error timeout=%v delta=%d", timed, execAttempts.Load()-beforeCount)
	}

	// 5. Server-side grep / grep_regex / tail_lines filtering on single & batch commands.
	grepped := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "command": "noisy", "grep": "ERROR",
	}))
	if grepped["total_lines"] != float64(25) || grepped["matched_lines"] != float64(3) || grepped["lines_truncated"] != false ||
		strings.Contains(grepped["output"].(string), "INFO") || !strings.Contains(grepped["output"].(string), "ERR-15") {
		t.Fatalf("grep single=%v", grepped)
	}
	regexTail := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "command": "noisy", "grep": `ERR-[0-9]+`, "grep_regex": true, "tail_lines": 2,
	}))
	if regexTail["total_lines"] != float64(25) || regexTail["matched_lines"] != float64(3) || regexTail["lines_truncated"] != true ||
		strings.Contains(regexTail["output"].(string), "ERR-05") || !strings.Contains(regexTail["output"].(string), "ERR-24") {
		t.Fatalf("grep_regex+tail_lines=%v", regexTail)
	}
	batchTail := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{
		"hardware_id": "board", "commands": []string{"noisy", "uname -a"}, "tail_lines": 1,
	}))
	bt0 := batchTail["results"].([]any)[0].(map[string]any)
	if bt0["output"] != "INFO line 25" || bt0["total_lines"] != float64(25) || bt0["lines_truncated"] != true {
		t.Fatalf("batch tail_lines=%v", bt0)
	}

	// 6. SSH batch commands with stop_on_error and grep/tail_lines.
	m := newMaterializeFixture(t, 4096)
	host, port := serveMaterializeSSH(t, m.device, "ssh-"+m.secret)
	now := time.Now().UTC()
	router := domain.HardwareResource{
		ID: domain.NewID("resource"), Description: "SSH batch", Mode: domain.HardwareModeNetwork,
		Network:  domain.HardwareNetworkConfig{Host: host, Port: port, Protocol: domain.HardwareProtocolSSH, SSHAuth: domain.HardwareSSHAuthPassword},
		Username: "root", CredentialRef: "fixture/ssh", PasswordConfigured: true, Access: domain.HardwareAccessReadWrite, CreatedAt: now, UpdatedAt: now,
	}
	if err := m.h.database.UpsertHardwareResource(m.h.ctx, router); err != nil {
		t.Fatal(err)
	}
	if err := m.h.database.ReplaceTaskHardwareBindings(m.h.ctx, m.task.ID, []domain.TaskHardwareBinding{
		{TaskID: m.task.ID, ID: "router", ResourceID: router.ID},
	}); err != nil {
		t.Fatal(err)
	}
	sshBatch := decodeToolJSON(t, m.mcpOn(t, "hardware_exec", map[string]any{
		"hardware_id": "router", "commands": []string{"echo1", "fail", "echo3"}, "stop_on_error": true,
	}))
	sshRes := sshBatch["results"].([]any)
	if sshBatch["mode"] != "ssh_exec" || len(sshRes) != 2 || sshBatch["completed_commands"] != float64(2) || sshBatch["stopped_early"] != true ||
		sshRes[1].(map[string]any)["exit_code"] != float64(7) || sshRes[1].(map[string]any)["stderr"] != "boom" {
		t.Fatalf("ssh batch=%v", sshBatch)
	}

	// 7. Validation errors: mutual exclusion, 1..10 limit, invalid grep_regex.
	tooMany := make([]string, 11)
	for i := range tooMany {
		tooMany[i] = "uname -a"
	}
	for _, invalid := range []map[string]any{
		{"hardware_id": "board", "command": "uname -a", "commands": []string{"uname -a"}},
		{"hardware_id": "board"},
		{"hardware_id": "board", "commands": []string{}},
		{"hardware_id": "board", "commands": tooMany},
		{"hardware_id": "board", "command": "uname -a", "grep": "(", "grep_regex": true},
		{"hardware_id": "board", "command": "uname -a", "grep_regex": true},
	} {
		if result := f.mcp(t, "hardware_exec", invalid); !result.IsError {
			t.Fatalf("invalid exec accepted: %v", invalid)
		}
	}
}

// servePushSSH handles SSH exec channels supporting `cat > 'P' && wc -c < 'P'`
// for ssh_push testing, storing pushed bytes in device.files.
func servePushSSH(t *testing.T, device *fakeDeviceFiles, password string, trustHost bool) (string, int) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) {
		if meta.User() == "root" && string(given) == password {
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
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, handErr := ssh.NewServerConn(conn, config)
				if handErr != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for req := range channels {
					ch, chReqs, chErr := req.Accept()
					if chErr != nil {
						return
					}
					go func() {
						for cr := range chReqs {
							if cr.Type != "exec" {
								_ = cr.Reply(false, nil)
								continue
							}
							length := binary.BigEndian.Uint32(cr.Payload)
							cmd := string(cr.Payload[4 : 4+length])
							_ = cr.Reply(true, nil)
							status := uint32(0)
							if rest, ok := strings.CutPrefix(cmd, "cat > "); ok {
								targetPath, _, parsed := unquoteShellPath(rest)
								if !parsed {
									status = 2
								} else {
									data, _ := io.ReadAll(ch)
									device.mu.Lock()
									device.calls = append(device.calls, cmd)
									device.files[targetPath] = data
									device.mu.Unlock()
									_, _ = fmt.Fprintf(ch, "%d\n", len(data))
								}
							} else {
								status = 1
							}
							_, _ = ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, status))
							_ = ch.Close()
						}
					}()
				}
			}()
		}
	}()
	home := t.TempDir()
	if trustHost {
		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		known, _ := ssh.NewPublicKey(publicKey)
		if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(knownhosts.Line([]string{listener.Addr().String()}, known)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	_, portText, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	return "127.0.0.1", port
}

func TestHardwareFilePushADBAndSSHSecurityBoundaries(t *testing.T) {
	base := newHardwareAuthorizationFixture(t, false)
	device := &fakeDeviceFiles{files: map[string][]byte{}}
	var adbPushCalls atomic.Int32
	var mu sync.Mutex
	var adbLastCmd string

	bound, err := base.h.database.Workspace(base.h.ctx, base.task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	workDir := base.task.TaskWorkspacePath
	if workDir == "" {
		workDir = bound.RootPath
	}
	scratchDir, err := workspace.EnsureScratchDir(base.h.ctx, bound, workDir, base.task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}

	streamOut := func(ctx context.Context, connection, target string, args []string, stdout io.Writer, timeout time.Duration) (hardware.ADBExecResult, error) {
		if len(args) == 2 && args[0] == "shell" {
			if code, ok := device.run(args[1], stdout); ok {
				return hardware.ADBExecResult{ExitCode: code}, nil
			}
		}
		return hardware.ADBExecResult{}, fmt.Errorf("unexpected streamOut args %q", args)
	}
	streamIn := func(ctx context.Context, connection, target string, args []string, stdin io.Reader, stdout io.Writer, timeout time.Duration) (hardware.ADBExecResult, error) {
		adbPushCalls.Add(1)
		if len(args) == 2 && args[0] == "exec-in" {
			if rest, ok := strings.CutPrefix(args[1], "cat > "); ok {
				remotePath, tail, parsed := unquoteShellPath(rest)
				if parsed && tail == "" {
					data, readErr := io.ReadAll(stdin)
					if readErr != nil {
						return hardware.ADBExecResult{}, readErr
					}
					mu.Lock()
					adbLastCmd = args[1]
					mu.Unlock()
					device.mu.Lock()
					device.files[remotePath] = data
					device.mu.Unlock()
					return hardware.ADBExecResult{ExitCode: 0}, nil
				}
			}
		}
		return hardware.ADBExecResult{}, fmt.Errorf("unexpected streamIn args %q", args)
	}

	secrets := &fakeSecretStore{values: map[string]string{"fixture/login": base.secret, "fixture/ssh": "ssh-" + base.secret}}
	api := httptest.NewServer(New(Config{
		Store: base.h.database, App: base.h.service, Auth: auth.NewService(base.h.database, "setup-test", time.Hour),
		AgentCapabilities: base.h.caps, Hardware: base.manager, Secrets: secrets,
		StreamADB: streamOut, StreamADBInput: streamIn, ScratchAttachmentLimit: 1024,
	}).Handler())
	t.Cleanup(api.Close)

	push := func(args map[string]any) coreMCPToolCall {
		t.Helper()
		return coreMCPCallTool(t, api.URL+"/api/v1/agent/hardware/mcp", base.token, "hardware_file_push", args)
	}

	// Prepare files: workspace file, scratch file, oversize file, empty file, outside symlink target.
	wsPayload := []byte{0x00, 0x01, 'F', 'W', 0xff, '\n', 'o', 'k'}
	if err := os.MkdirAll(filepath.Join(workDir, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "artifacts", "fw.bin"), wsPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	scratchPayload := []byte("scratch-patch-payload\n")
	scratchFile := filepath.Join(scratchDir, "patch.bin")
	if err := os.WriteFile(scratchFile, scratchPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "artifacts", "big.bin"), make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "artifacts", "empty.bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(workDir, "artifacts", "escape.link")); err != nil {
		t.Fatal(err)
	}

	// 1. adb_push from Task workspace relative path succeeds and confirms size + SHA-256 without leaks.
	wsSum := sha256.Sum256(wsPayload)
	pushedWS := decodeToolJSON(t, push(map[string]any{
		"hardware_id": "device", "target": "adb_push",
		"source_path": "artifacts/fw.bin", "remote_path": "/data/local/tmp/fw.bin",
	}))
	if pushedWS["confirmed"] != true || pushedWS["size"] != float64(len(wsPayload)) ||
		pushedWS["sha256"] != hex.EncodeToString(wsSum[:]) || pushedWS["target"] != "adb_push" {
		t.Fatalf("adb_push workspace=%v", pushedWS)
	}
	if !bytes.Equal(device.files["/data/local/tmp/fw.bin"], wsPayload) {
		t.Fatalf("remote adb payload mismatch")
	}
	mu.Lock()
	gotADBCmd := adbLastCmd
	mu.Unlock()
	if gotADBCmd != "cat > '/data/local/tmp/fw.bin'" {
		t.Fatalf("adb command=%q", gotADBCmd)
	}
	if text := fmt.Sprint(pushedWS); strings.Contains(text, workDir) || strings.Contains(text, "192.0.2.24") || strings.Contains(text, base.secret) {
		t.Fatalf("adb_push leaked local path or target: %v", pushedWS)
	}

	// 2. adb_push from calling Agent's scratch path succeeds.
	scSum := sha256.Sum256(scratchPayload)
	pushedScratch := decodeToolJSON(t, push(map[string]any{
		"hardware_id": "device", "target": "adb_push",
		"source_path": scratchFile, "remote_path": "/data/local/tmp/patch.bin",
	}))
	if pushedScratch["confirmed"] != true || pushedScratch["size"] != float64(len(scratchPayload)) ||
		pushedScratch["sha256"] != hex.EncodeToString(scSum[:]) {
		t.Fatalf("adb_push scratch=%v", pushedScratch)
	}
	if strings.Contains(fmt.Sprint(pushedScratch), scratchDir) {
		t.Fatalf("adb_push leaked scratch path: %v", pushedScratch)
	}

	// 3. Direct HTTP route works identically.
	httpResp := agentRequest(t, api.URL+"/api/v1/agent/hardware/device/push", http.MethodPost, base.token, map[string]any{
		"target": "adb_push", "source_path": "artifacts/fw.bin", "remote_path": "/data/local/tmp/http.bin",
	})
	var httpBody map[string]any
	decodeResponse(t, httpResp, &httpBody)
	if httpResp.StatusCode != http.StatusOK || httpBody["confirmed"] != true {
		t.Fatalf("HTTP push status=%d body=%v", httpResp.StatusCode, httpBody)
	}

	// 4. Path traversal, symlink escape, absolute outside path, .git, oversize, empty file ALL rejected with ZERO device calls.
	beforeADB := adbPushCalls.Load()
	for _, tc := range []struct {
		name string
		args map[string]any
		code string
	}{
		{"traversal", map[string]any{"source_path": "../secret.txt", "remote_path": "/data/local/tmp/x"}, "hardware_push_path_invalid"},
		{"outside abs", map[string]any{"source_path": outsideFile, "remote_path": "/data/local/tmp/x"}, "hardware_push_path_invalid"},
		{"git path", map[string]any{"source_path": ".git/config", "remote_path": "/data/local/tmp/x"}, "hardware_push_path_invalid"},
		{"other agent context", map[string]any{"source_path": ".aha2-context/" + base.task.ID + "/main/task.md", "remote_path": "/data/local/tmp/x"}, "hardware_push_path_invalid"},
		{"symlink escape", map[string]any{"source_path": "artifacts/escape.link", "remote_path": "/data/local/tmp/x"}, "hardware_push_file_unavailable"},
		{"missing file", map[string]any{"source_path": "artifacts/nope.bin", "remote_path": "/data/local/tmp/x"}, "hardware_push_file_unavailable"},
		{"oversize", map[string]any{"source_path": "artifacts/big.bin", "remote_path": "/data/local/tmp/x"}, "hardware_file_too_large"},
		{"empty", map[string]any{"source_path": "artifacts/empty.bin", "remote_path": "/data/local/tmp/x"}, "hardware_file_too_large"},
		{"relative remote", map[string]any{"source_path": "artifacts/fw.bin", "remote_path": "tmp/x"}, "invalid_arguments"},
		{"dir remote", map[string]any{"source_path": "artifacts/fw.bin", "remote_path": "/tmp/"}, "invalid_arguments"},
		{"wrong target protocol", map[string]any{"target": "ssh_push", "source_path": "artifacts/fw.bin", "remote_path": "/tmp/x"}, "hardware_push_unavailable"},
	} {
		tc.args["hardware_id"] = "device"
		if _, ok := tc.args["target"]; !ok {
			tc.args["target"] = "adb_push"
		}
		res := push(tc.args)
		if !res.IsError || !strings.Contains(res.Text, tc.code) {
			t.Fatalf("%s: want %s, got %#v", tc.name, tc.code, res)
		}
	}
	if adbPushCalls.Load() != beforeADB {
		t.Fatalf("rejected push calls still contacted ADB device: delta=%d", adbPushCalls.Load()-beforeADB)
	}

	// 5. Read-only ADB device is refused with HTTP 403 before touching file or device.
	roADB := base.adb
	roADB.Access = domain.HardwareAccessReadOnly
	if err := base.h.database.UpsertHardwareResource(base.h.ctx, roADB); err != nil {
		t.Fatal(err)
	}
	if res := push(map[string]any{
		"hardware_id": "device", "target": "adb_push",
		"source_path": "artifacts/fw.bin", "remote_path": "/data/local/tmp/denied.bin",
	}); res.Status != http.StatusForbidden {
		t.Fatalf("read-only adb_push=%#v", res)
	}
	if adbPushCalls.Load() != beforeADB {
		t.Fatal("read-only adb_push reached device")
	}

	// 6. ssh_push success, hostile remote path quoting, read-only rejection, and unknown host key rejection.
	sshHost, sshPort := servePushSSH(t, device, "ssh-"+base.secret, true)
	now := time.Now().UTC()
	router := domain.HardwareResource{
		ID: domain.NewID("resource"), Description: "SSH push target", Mode: domain.HardwareModeNetwork,
		Network:  domain.HardwareNetworkConfig{Host: sshHost, Port: sshPort, Protocol: domain.HardwareProtocolSSH, SSHAuth: domain.HardwareSSHAuthPassword},
		Username: "root", CredentialRef: "fixture/ssh", PasswordConfigured: true, Access: domain.HardwareAccessReadWrite, CreatedAt: now, UpdatedAt: now,
	}
	if err := base.h.database.UpsertHardwareResource(base.h.ctx, router); err != nil {
		t.Fatal(err)
	}
	if err := base.h.database.ReplaceTaskHardwareBindings(base.h.ctx, base.task.ID, []domain.TaskHardwareBinding{
		{TaskID: base.task.ID, ID: "board", ResourceID: base.board.ID},
		{TaskID: base.task.ID, ID: "device", ResourceID: base.adb.ID},
		{TaskID: base.task.ID, ID: "router", ResourceID: router.ID},
	}); err != nil {
		t.Fatal(err)
	}
	hostileRemote := "/tmp/a'; touch /pwned; echo '$(id)"
	pushedSSH := decodeToolJSON(t, push(map[string]any{
		"hardware_id": "router", "target": "ssh_push",
		"source_path": "artifacts/fw.bin", "remote_path": hostileRemote,
	}))
	if pushedSSH["confirmed"] != true || pushedSSH["size"] != float64(len(wsPayload)) ||
		pushedSSH["sha256"] != hex.EncodeToString(wsSum[:]) || pushedSSH["target"] != "ssh_push" {
		t.Fatalf("ssh_push=%v", pushedSSH)
	}
	if !bytes.Equal(device.files[hostileRemote], wsPayload) {
		t.Fatal("ssh_push remote content mismatch")
	}
	if text := fmt.Sprint(pushedSSH); strings.Contains(text, base.secret) || strings.Contains(text, workDir) || strings.Contains(text, strconv.Itoa(sshPort)) {
		t.Fatalf("ssh_push leaked secret/local path/target: %v", pushedSSH)
	}

	// Read-only SSH rejection.
	router.Access = domain.HardwareAccessReadOnly
	if err := base.h.database.UpsertHardwareResource(base.h.ctx, router); err != nil {
		t.Fatal(err)
	}
	if res := push(map[string]any{
		"hardware_id": "router", "target": "ssh_push",
		"source_path": "artifacts/fw.bin", "remote_path": "/tmp/ro.bin",
	}); res.Status != http.StatusForbidden {
		t.Fatalf("read-only ssh_push=%#v", res)
	}

	// Unknown SSH host key rejection.
	router.Access = domain.HardwareAccessReadWrite
	if err := base.h.database.UpsertHardwareResource(base.h.ctx, router); err != nil {
		t.Fatal(err)
	}
	untrustedPushHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(untrustedPushHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(untrustedPushHome, ".ssh", "known_hosts"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", untrustedPushHome)
	unknownKey := push(map[string]any{
		"hardware_id": "router", "target": "ssh_push",
		"source_path": "artifacts/fw.bin", "remote_path": "/tmp/untrusted.bin",
	})
	if !unknownKey.IsError || !strings.Contains(unknownKey.Text, "ssh_host_key_unknown") || strings.Contains(unknownKey.Text, base.secret) {
		t.Fatalf("untrusted ssh_push=%#v", unknownKey)
	}
}
