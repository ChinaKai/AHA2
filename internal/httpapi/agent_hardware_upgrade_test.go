package httpapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
)

func decodeToolJSON(t *testing.T, call coreMCPToolCall) map[string]any {
	t.Helper()
	if call.Status != http.StatusOK || call.IsError {
		t.Fatalf("tool failed: %#v", call)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(call.Text), &payload); err != nil {
		t.Fatalf("tool result is not JSON: %s", call.Text)
	}
	return payload
}

func TestHardwareListReportsProtocolAndLoginStateWithoutSensitiveFields(t *testing.T) {
	f := newHardwareMCPFixture(t)
	call := f.call(t, f.token, "hardware_list", map[string]any{})
	payload := decodeToolJSON(t, call)
	items := payload["hardware"].([]any)
	views := map[string]map[string]any{}
	for _, raw := range items {
		item := raw.(map[string]any)
		transports := item["transports"].([]any)
		views[item["hardware_id"].(string)] = transports[0].(map[string]any)
	}
	board, router := views["board"], views["router"]
	if board["protocol"] != "serial" || board["login_configured"] != true || board["login_state"] != "disconnected" ||
		board["authenticated"] != false || board["exec_tool"] != "hardware_exec" || board["adb_connection"] != nil {
		t.Fatalf("serial view=%v", board)
	}
	if router["protocol"] != "ssh" || router["login_configured"] != true || router["exec_tool"] != "hardware_exec" {
		t.Fatalf("ssh view=%v", router)
	}
	for _, needle := range []string{"/dev/ttyUSB7", "10.20.30.40", `"22"`, ":22", "admin", "vault:", "hw-secret", "net-secret", "password\":", "username", "endpoint", "host", "ssh_auth", "credential"} {
		if strings.Contains(call.Text, needle) {
			t.Fatalf("hardware_list leaked %q: %s", needle, call.Text)
		}
	}

	g := newHardwareAuthorizationFixture(t, false)
	payload = decodeToolJSON(t, g.mcp(t, "hardware_list", map[string]any{}))
	for _, raw := range payload["hardware"].([]any) {
		item := raw.(map[string]any)
		view := item["transports"].([]any)[0].(map[string]any)
		switch item["hardware_id"] {
		case "device":
			if view["protocol"] != "adb" || view["adb_connection"] != "wireless" || view["login_configured"] != false || view["exec_tool"] != "hardware_adb_exec" {
				t.Fatalf("adb view=%v", view)
			}
		case "board":
			if view["protocol"] != "raw" || view["login_configured"] != true {
				t.Fatalf("raw view=%v", view)
			}
		}
	}
	if text := g.mcp(t, "hardware_list", map[string]any{}).Text; strings.Contains(text, "192.0.2.24") || strings.Contains(text, "5555") || strings.Contains(text, "fixture-user") || strings.Contains(text, g.secret) {
		t.Fatalf("hardware_list leaked a target or credential: %s", text)
	}
	// Connected: the live login state is reported.
	if result := g.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board"}); result.IsError {
		t.Fatalf("connect=%#v", result)
	}
	g.connection(t)
	payload = decodeToolJSON(t, g.mcp(t, "hardware_list", map[string]any{}))
	for _, raw := range payload["hardware"].([]any) {
		item := raw.(map[string]any)
		if item["hardware_id"] == "board" {
			view := item["transports"].([]any)[0].(map[string]any)
			if view["connected"] != true || view["login_state"] != "waiting" || view["authenticated"] != false {
				t.Fatalf("connected view=%v", view)
			}
		}
	}
}

// fakeShell answers the hardware_exec marker protocol like a minimal
// BusyBox shell: it echoes input, prints the begin marker, the command
// output and the end marker with the exit status. "split127" sends the end
// marker's exit status in two chunks, as a slow serial line does.
func fakeShell(t *testing.T, conn net.Conn, secret string) {
	t.Helper()
	command := regexp.MustCompile(`^echo "__AHA_X""([0-9a-f]+)_B"; eval '((?:[^']|'\\'')*)'; echo "__AHA_X""([0-9a-f]+)_E:\$\?_"$`)
	go func() {
		reader := bufio.NewReader(conn)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			reply, later := line+"\r\n", ""
			if match := command.FindStringSubmatch(line); match != nil {
				nonce, body := match[1], strings.ReplaceAll(match[2], `'\''`, `'`)
				end := "__AHA_X" + nonce + "_E:"
				reply += "__AHA_X" + nonce + "_B\r\n"
				switch body {
				case "uname -a":
					reply += "\x1b[1mLinux\x1b[0m fixture 6.1\r\n" + end + "0_\r\n$ "
				case "false":
					reply += end + "1_\r\n$ "
				case "cat secret":
					reply += "token=" + secret + "\r\n" + end + "0_\r\n$ "
				case "echo 'quoted' ;":
					reply += "quoted\r\n" + end + "0_\r\n$ "
				case "hang":
					reply += "partial output\r\n"
				case "split127":
					reply += "sh: split127: not found\r\n" + end + "1"
					later = "27_\r\n$ "
				}
			} else if line == "status" {
				reply += "OK ready\r\n$ "
			}
			if _, err := conn.Write([]byte(reply)); err != nil {
				return
			}
			if later != "" {
				// Longer than the 50 ms wait poll, so the first chunk is
				// observed on its own.
				time.Sleep(300 * time.Millisecond)
				if _, err := conn.Write([]byte(later)); err != nil {
					return
				}
			}
		}
	}()
}

func TestHardwareCursorsSendWaitAndTerminalExec(t *testing.T) {
	f := newHardwareAuthorizationFixture(t, false)
	connect := decodeToolJSON(t, f.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board"}))
	connectCursor, _ := connect["next_after"].(float64)
	if connectCursor < 1 || connect["login_status"] != "waiting" {
		t.Fatalf("connect=%v", connect)
	}
	conn := f.connection(t)
	// The login is still armed: a command must not be typed into it.
	pending := f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "uname -a"})
	if !pending.IsError || !strings.Contains(pending.Text, "hardware_login_pending") {
		t.Fatalf("exec during login=%#v", pending)
	}
	_, _ = conn.Write([]byte("$ "))
	deadline := time.Now().Add(3 * time.Second)
	for f.manager.Status(f.task.ID, "board", "network", false).LoginStatus != "authenticated" {
		if time.Now().After(deadline) {
			t.Fatal("fixture shell did not authenticate")
		}
		time.Sleep(10 * time.Millisecond)
	}
	fakeShell(t, conn, f.secret)

	// Plain send: cursors bracket the recorded input and never go backwards.
	sent := decodeToolJSON(t, f.mcp(t, "hardware_send", map[string]any{"hardware_id": "board", "data": "noop\n"}))
	before, after := sent["before_after"].(float64), sent["next_after"].(float64)
	if before < connectCursor || after <= before || sent["output"] != nil {
		t.Fatalf("send cursors=%v (connect %v)", sent, connectCursor)
	}
	// Send and wait for the expected text.
	waited := decodeToolJSON(t, f.mcp(t, "hardware_send", map[string]any{"hardware_id": "board", "data": "status\n", "expect": "OK ready"}))
	if waited["matched"] != true || waited["timed_out"] != false || !strings.Contains(waited["output"].(string), "OK ready") ||
		waited["next_after"].(float64) <= waited["before_after"].(float64) || waited["before_after"].(float64) < after {
		t.Fatalf("send wait=%v", waited)
	}
	missed := decodeToolJSON(t, f.mcp(t, "hardware_send", map[string]any{"hardware_id": "board", "data": "noop\n", "expect": "NEVER.*", "expect_regex": true, "wait_ms": 300}))
	if missed["matched"] != false || missed["timed_out"] != true {
		t.Fatalf("send miss=%v", missed)
	}
	if bad := f.mcp(t, "hardware_send", map[string]any{"hardware_id": "board", "data": "x", "wait_ms": 15001}); !bad.IsError {
		t.Fatal("wait_ms above 15000 was accepted")
	}
	if bad := f.mcp(t, "hardware_send", map[string]any{"hardware_id": "board", "data": "x", "expect": "(", "expect_regex": true}); !bad.IsError || !strings.Contains(bad.Text, "hardware_wait_invalid") {
		t.Fatalf("bad regex=%#v", bad)
	}

	// Terminal exec: marker protocol, ANSI stripped, exact exit status.
	ok := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "uname -a"}))
	if ok["mode"] != "terminal" || ok["completed"] != true || ok["timed_out"] != false || ok["exit_code"] != float64(0) || ok["output"] != "Linux fixture 6.1" {
		t.Fatalf("exec ok=%v", ok)
	}
	failed := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "false"}))
	if failed["exit_code"] != float64(1) || failed["output"] != "" || failed["completed"] != true {
		t.Fatalf("exec false=%v", failed)
	}
	secret := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "cat secret"}))
	if strings.Contains(secret["output"].(string), f.secret) || !strings.Contains(secret["output"].(string), "token=") {
		t.Fatalf("exec leaked the stored credential: %v", secret)
	}
	quoted := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "echo 'quoted' ;"}))
	if quoted["exit_code"] != float64(0) || quoted["output"] != "quoted" {
		t.Fatalf("exec quoted=%v", quoted)
	}
	hung := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "hang", "timeout_seconds": 1}))
	if hung["timed_out"] != true || hung["completed"] != false || hung["exit_code"] != nil || hung["output"] != "partial output" {
		t.Fatalf("exec hang=%v", hung)
	}
	for _, invalid := range []map[string]any{
		{"hardware_id": "board", "command": "ls\nreboot"},
		{"hardware_id": "board", "command": "ls", "timeout_seconds": 121},
	} {
		if result := f.mcp(t, "hardware_exec", invalid); !result.IsError {
			t.Fatalf("invalid exec accepted: %v", invalid)
		}
	}
	if adb := f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "device", "command": "id"}); !adb.IsError || !strings.Contains(adb.Text, "hardware_exec_unavailable") {
		t.Fatalf("exec on ADB=%#v", adb)
	}
	// The Agent HTTP route returns the same result shape.
	response := agentRequest(t, f.server.URL+"/api/v1/agent/hardware/board/exec", http.MethodPost, f.token, map[string]any{"command": "uname -a"})
	var body map[string]any
	decodeResponse(t, response, &body)
	if response.StatusCode != http.StatusOK || body["exit_code"] != float64(0) || body["output"] != "Linux fixture 6.1" {
		t.Fatalf("HTTP exec status=%d body=%v", response.StatusCode, body)
	}
	// Login returns the cursor too.
	login := decodeToolJSON(t, f.mcp(t, "hardware_login", map[string]any{"hardware_id": "board"}))
	if login["next_after"].(float64) < ok["next_after"].(float64) || login["login_status"] == nil {
		t.Fatalf("login=%v", login)
	}
}

func TestHardwareExecAndSendRespectReadOnlyHardware(t *testing.T) {
	f := newHardwareMCPFixture(t)
	// router is a read-only SSH resource: no exec, no send, no HTTP route.
	for _, path := range []string{"/exec", "/send"} {
		response := agentRequest(t, f.h.server.URL+"/api/v1/agent/hardware/router"+path+"?transport=network", http.MethodPost, f.token, map[string]any{"command": "id", "data": "x"})
		response.Body.Close()
		if response.StatusCode != http.StatusForbidden && response.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s on read-only hardware status=%d", path, response.StatusCode)
		}
	}
	result := f.call(t, f.token, "hardware_exec", map[string]any{"hardware_id": "router", "command": "id"})
	if result.Status != http.StatusForbidden && !result.IsError {
		t.Fatalf("read-only exec=%#v", result)
	}
}

func appendFixtureIO(t *testing.T, f *hardwareMCPFixture, direction, data, source string) int64 {
	t.Helper()
	sequence, err := f.h.database.AppendHardwareIO(f.h.ctx, domain.HardwareIOEvent{
		ID: domain.NewID("hardware_io"), TaskID: f.task.ID, HardwareID: "board", Transport: domain.HardwareTransportSerial,
		Direction: direction, Data: data, Encoding: "text", Source: source, CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return sequence
}

func TestHardwareTerminalReadCoalescesStripsAndFiltersWithAdvancingCursor(t *testing.T) {
	f := newHardwareMCPFixture(t)
	start := f.serial[len(f.serial)-1]
	appendFixtureIO(t, f, "rx", "una", "runtime")
	appendFixtureIO(t, f, "rx", "me -a\r\n\x1b]3008;start=1\x1b\\\x1b[01;32mLinux\x1b[0m bo", "runtime-prompt")
	appendFixtureIO(t, f, "rx", "ard\r\n", "runtime")
	appendFixtureIO(t, f, "tx", "ls\\r\\n", "agent:main")
	for index := 0; index < 30; index++ {
		appendFixtureIO(t, f, "rx", "LOG noise line\r\n", "runtime")
	}
	appendFixtureIO(t, f, "rx", "ERROR disk failed\r\nLOG tail\r\n", "runtime")
	last := appendFixtureIO(t, f, "tx", "uptime\\r\\n", "agent:main")

	read := func(args map[string]any) map[string]any {
		t.Helper()
		args["hardware_id"] = "board"
		return decodeToolJSON(t, f.call(t, f.token, "hardware_terminal_read", args))
	}
	merged := read(map[string]any{"after": start, "limit": 100})
	items := merged["items"].([]any)
	first := items[0].(map[string]any)
	if first["data"] != "uname -a\r\nLinux board\r\n" || first["first_sequence"] != float64(start+1) || first["source"] != "runtime" {
		t.Fatalf("merged first row=%v", first)
	}
	if merged["next_after"] != float64(last) || len(items) >= 36 {
		t.Fatalf("merged page rows=%d next_after=%v", len(items), merged["next_after"])
	}
	raw := read(map[string]any{"after": start, "limit": 3, "coalesce": false, "strip_ansi": false})
	rawItems := raw["items"].([]any)
	if len(rawItems) != 3 || !strings.Contains(rawItems[1].(map[string]any)["data"].(string), "\x1b]3008") || rawItems[1].(map[string]any)["source"] != "runtime" {
		t.Fatalf("raw rows=%v", rawItems)
	}
	exact := read(map[string]any{"after": start, "limit": 3, "encoding": "base64"})
	exactItems := exact["items"].([]any)
	decoded, _ := base64.StdEncoding.DecodeString(exactItems[1].(map[string]any)["data"].(string))
	if len(exactItems) != 3 || !strings.HasPrefix(string(decoded), "me -a\r\n\x1b]3008") {
		t.Fatalf("base64 rows=%v", exactItems)
	}
	if bad := f.call(t, f.token, "hardware_terminal_read", map[string]any{"hardware_id": "board", "encoding": "hex", "coalesce": true}); !bad.IsError {
		t.Fatal("hex accepted coalesce")
	}
	if bad := f.call(t, f.token, "hardware_terminal_read", map[string]any{"hardware_id": "board", "grep": "(", "grep_regex": true}); !bad.IsError {
		t.Fatal("invalid regex accepted")
	}
	// Direction filter: tx rows disappear but the cursor still reaches the
	// newest scanned row, which is a tx row.
	rxOnly := read(map[string]any{"after": start, "direction": "rx"})
	for _, item := range rxOnly["items"].([]any) {
		if item.(map[string]any)["direction"] != "rx" {
			t.Fatalf("direction filter kept %v", item)
		}
	}
	if rxOnly["next_after"] != float64(last) {
		t.Fatalf("rx-only cursor=%v want %d", rxOnly["next_after"], last)
	}
	hexRX := read(map[string]any{"after": start, "direction": "rx", "encoding": "hex"})
	if hexRX["next_after"] != float64(last) {
		t.Fatalf("hex rx-only cursor=%v want %d", hexRX["next_after"], last)
	}
	// grep returns only matching lines with counts; no match still advances.
	grep := read(map[string]any{"after": start, "grep": "ERROR"})
	lines, _ := grep["lines"].([]any)
	if len(lines) != 1 || lines[0] != "ERROR disk failed" || grep["matched_lines"] != float64(1) || grep["total_items"] != float64(36) || grep["next_after"] != float64(last) {
		t.Fatalf("grep=%v", grep)
	}
	none := read(map[string]any{"after": start, "grep": "^PANIC", "grep_regex": true})
	if none["lines"] != nil || none["matched_lines"] != float64(0) || none["next_after"] != float64(last) {
		t.Fatalf("grep none=%v", none)
	}
	tail := read(map[string]any{"after": start, "direction": "rx", "tail_lines": 2})
	tailLines := tail["lines"].([]any)
	if len(tailLines) != 2 || tailLines[0] != "ERROR disk failed" || tailLines[1] != "LOG tail" || tail["lines_truncated"] != true {
		t.Fatalf("tail=%v", tail)
	}
	// Incremental read from the advanced cursor sees nothing old again.
	again := read(map[string]any{"after": last, "grep": "LOG"})
	if again["lines"] != nil || again["next_after"] != float64(last) {
		t.Fatalf("incremental=%v", again)
	}
	fresh := appendFixtureIO(t, f, "rx", "LOG new\r\n", "runtime")
	next := read(map[string]any{"after": last, "grep": "LOG"})
	if lines := next["lines"].([]any); len(lines) != 1 || lines[0] != "LOG new" || next["next_after"] != float64(fresh) {
		t.Fatalf("next=%v", next)
	}
}

func TestHardwareTerminalLinesFitKeepsCursorBeforeFirstDroppedLine(t *testing.T) {
	page := domain.HardwareIOPage{}
	for index := 1; index <= 40; index++ {
		page.Items = append(page.Items, domain.HardwareIOEvent{Sequence: int64(index), Direction: "rx", Data: strings.Repeat("x", 3000) + "\n", Source: "runtime"})
	}
	options := hardwareTerminalReadOptions{Direction: "all", Coalesce: true, StripANSI: true, Grep: "x"}
	view := agentHardwareMCPTerminalTextView("board", "serial", 0, page, options)
	fitted, err := fitHardwareMCPTerminalLines(json.RawMessage(`1`), view, 0, false)
	if err != nil || len(fitted.Lines) == 0 || len(fitted.Lines) >= 40 || !fitted.Truncated {
		t.Fatalf("fit lines=%d truncated=%v err=%v", len(fitted.Lines), fitted.Truncated, err)
	}
	// Lines are cut at 2 KiB; resuming never skips the first dropped line.
	if fitted.NextAfter >= int64(len(fitted.Lines)+1) {
		t.Fatalf("cursor %d skips dropped lines (kept %d)", fitted.NextAfter, len(fitted.Lines))
	}
	tail, err := fitHardwareMCPTerminalLines(json.RawMessage(`1`), view, 0, true)
	if err != nil || tail.NextAfter != 40 || !tail.LinesTruncated {
		t.Fatalf("tail fit next=%d truncated=%v err=%v", tail.NextAfter, tail.LinesTruncated, err)
	}
}

func TestADBOutputEncodingAutoTextAndBinary(t *testing.T) {
	cases := []struct {
		name      string
		data      string
		truncated bool
		want      bool
	}{
		{"getprop", "[ro.product.model]: [Pixel]\n", false, true},
		{"chinese", "设备型号：测试\r\n", false, true},
		{"colour", "\x1b[32mOK\x1b[0m\n", false, true},
		{"cut rune", "abc设"[:5], true, true},
		{"png", "\x89PNG\r\n\x1a\n", false, false},
		{"gzip", "\x1f\x8b\x08\x00", false, false},
		{"zip", "PK\x03\x04rest", false, false},
		{"nul", "abc\x00def", false, false},
		{"controls", strings.Repeat("\x01\x02", 10) + "text", false, false},
		{"invalid", "abc\xff", false, false},
		{"tar", strings.Repeat("a", 257) + "ustar\x0000", false, false},
	}
	for _, test := range cases {
		if got := adbOutputIsText([]byte(test.data), test.truncated); got != test.want {
			t.Fatalf("%s: text=%v want %v", test.name, got, test.want)
		}
	}
}

func TestADBExecEncodingOverMCPAndHTTPCompatibility(t *testing.T) {
	f := newHardwareAuthorizationFixture(t, false)
	output := []byte("[ro.serialno]: [abc]\n")
	server := httptest.NewServer(New(Config{Store: f.h.database, App: f.h.service, Auth: auth.NewService(f.h.database, "setup-test", time.Hour), AgentCapabilities: f.h.caps, Hardware: f.manager, ExecuteADB: func(context.Context, string, []string, []byte, time.Duration) (hardware.ADBExecResult, error) {
		return hardware.ADBExecResult{Stdout: output, Stderr: []byte("warn\n")}, nil
	}}).Handler())
	defer server.Close()
	call := func(args map[string]any) map[string]any {
		t.Helper()
		args["hardware_id"] = "device"
		args["args"] = []string{"shell", "getprop"}
		return decodeToolJSON(t, coreMCPCallTool(t, server.URL+"/api/v1/agent/hardware/mcp", f.token, "hardware_adb_exec", args))
	}
	auto := call(map[string]any{})
	if auto["stdout"] != string(output) || auto["stdout_encoding"] != "text" || auto["stdout_base64"] != nil || auto["stderr"] != "warn\n" {
		t.Fatalf("auto text=%v", auto)
	}
	forced := call(map[string]any{"encoding": "base64"})
	if forced["stdout_base64"] != base64.StdEncoding.EncodeToString(output) || forced["stdout"] != nil || forced["stdout_encoding"] != "base64" {
		t.Fatalf("base64=%v", forced)
	}
	output = []byte("\x89PNG\r\n\x1a\n\x00\x00")
	binary := call(map[string]any{})
	if binary["stdout_encoding"] != "base64" || binary["stdout_base64"] != base64.StdEncoding.EncodeToString(output) || binary["stdout"] != nil {
		t.Fatalf("auto binary=%v", binary)
	}
	output = []byte("ok\xffend")
	text := call(map[string]any{"encoding": "text"})
	if text["stdout"] != "ok\uFFFDend" || text["stdout_invalid_utf8"] != true || text["stdout_encoding"] != "text" {
		t.Fatalf("forced text=%v", text)
	}
	if bad := coreMCPCallTool(t, server.URL+"/api/v1/agent/hardware/mcp", f.token, "hardware_adb_exec", map[string]any{"hardware_id": "device", "args": []string{"shell", "id"}, "encoding": "hex"}); !bad.IsError {
		t.Fatal("unknown encoding accepted")
	}
	// Plain HTTP keeps the base64 default for existing scripts.
	output = []byte("plain")
	response := agentRequest(t, server.URL+"/api/v1/agent/hardware/device/adb/exec", http.MethodPost, f.token, map[string]any{"args": []string{"shell", "id"}})
	var body map[string]any
	decodeResponse(t, response, &body)
	if body["stdout_base64"] != base64.StdEncoding.EncodeToString(output) || body["stdout_encoding"] != "base64" || body["stdout"] != nil {
		t.Fatalf("HTTP default=%v", body)
	}
	response = agentRequest(t, server.URL+"/api/v1/agent/hardware/device/adb/exec", http.MethodPost, f.token, map[string]any{"args": []string{"shell", "id"}, "encoding": "auto"})
	decodeResponse(t, response, &body)
	if body["stdout"] != "plain" {
		t.Fatalf("HTTP auto=%v", body)
	}
	// Quote-heavy text stays within the bounded MCP response.
	output = []byte(strings.Repeat(`"\`, 20<<10))
	heavy := coreMCPCallTool(t, server.URL+"/api/v1/agent/hardware/mcp", f.token, "hardware_adb_exec", map[string]any{"hardware_id": "device", "args": []string{"shell", "id"}})
	if heavy.IsError || len(heavy.Text) > 64<<10 || !strings.Contains(heavy.Text, `"stdout_truncated":true`) {
		t.Fatalf("quote-heavy size=%d truncated=%v", len(heavy.Text), strings.Contains(heavy.Text, `"stdout_truncated":true`))
	}
}

// TestHardwareTerminalExecOnRealShells drives the marker protocol through
// real dash, BusyBox sh and bash reading the connection: trailing ";", a
// trailing "# comment", single quotes and a multi-digit status all complete
// with the exact exit code.
func TestHardwareTerminalExecOnRealShells(t *testing.T) {
	shells := [][]string{{"dash", "-s"}, {"busybox", "sh", "-s"}, {"bash", "--norc", "-s"}}
	ran := 0
	for _, shell := range shells {
		path, err := exec.LookPath(shell[0])
		if err != nil {
			continue
		}
		ran++
		t.Run(shell[0], func(t *testing.T) {
			f := newHardwareAuthorizationFixture(t, false)
			if result := f.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board"}); result.IsError {
				t.Fatalf("connect=%#v", result)
			}
			conn := f.connection(t)
			_, _ = conn.Write([]byte("$ "))
			deadline := time.Now().Add(3 * time.Second)
			for f.manager.Status(f.task.ID, "board", "network", false).LoginStatus != "authenticated" {
				if time.Now().After(deadline) {
					t.Fatal("fixture shell did not authenticate")
				}
				time.Sleep(10 * time.Millisecond)
			}
			process := exec.Command(path, shell[1:]...)
			process.Stdin, process.Stdout, process.Stderr = conn, conn, conn
			process.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
			if err := process.Start(); err != nil {
				t.Fatal(err)
			}
			// Close the connection first: Wait also waits for the goroutine
			// copying it into the shell's stdin.
			t.Cleanup(func() { _ = conn.Close(); _ = process.Process.Kill(); _ = process.Wait() })
			for _, tc := range []struct {
				command, output string
				exitCode        float64
			}{
				{"false;", "", 1},
				{"echo hi # trailing comment", "hi", 0},
				{`printf '%s\n' "it's"`, "it's", 0},
				{"aha_missing_command_1218", "", 127},
				{"(exit 42) ;", "", 42},
			} {
				result := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": tc.command, "timeout_seconds": 10}))
				if result["completed"] != true || result["exit_code"] != tc.exitCode {
					t.Fatalf("%q: %v", tc.command, result)
				}
				if tc.exitCode == 127 {
					if !strings.Contains(result["output"].(string), "not found") {
						t.Fatalf("%q output=%q", tc.command, result["output"])
					}
				} else if result["output"] != tc.output {
					t.Fatalf("%q output=%q want %q", tc.command, result["output"], tc.output)
				}
			}
		})
	}
	if ran == 0 {
		t.Skip("no dash, busybox or bash on this host")
	}
}

// TestHardwareTerminalExecSplitExitStatus: a multi-digit status arriving in
// two serial chunks ("_E:1" then "27_") is read only once the closing "_"
// arrives. The stored credential ends with "2": a history page that starts
// with the second chunk "27_" masks its leading "2" as a possible end of a
// credential begun earlier, so the wait must redact its whole window at once
// instead of joining separately redacted polls, and still report 127.
func TestHardwareTerminalExecSplitExitStatus(t *testing.T) {
	f := newHardwareAuthorizationFixtureWithSecretSuffix(t, false, "2")
	if result := f.mcp(t, "hardware_connect", map[string]any{"hardware_id": "board"}); result.IsError {
		t.Fatalf("connect=%#v", result)
	}
	conn := f.connection(t)
	_, _ = conn.Write([]byte("$ "))
	deadline := time.Now().Add(3 * time.Second)
	for f.manager.Status(f.task.ID, "board", "network", false).LoginStatus != "authenticated" {
		if time.Now().After(deadline) {
			t.Fatal("fixture shell did not authenticate")
		}
		time.Sleep(10 * time.Millisecond)
	}
	fakeShell(t, conn, f.secret)
	for range 2 {
		split := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "split127", "timeout_seconds": 5}))
		if split["exit_code"] != float64(127) || split["completed"] != true || split["output"] != "sh: split127: not found" {
			t.Fatalf("exec split status=%v", split)
		}
	}
	// Nothing of the split status is left for the next command.
	next := decodeToolJSON(t, f.mcp(t, "hardware_exec", map[string]any{"hardware_id": "board", "command": "uname -a"}))
	if next["exit_code"] != float64(0) || next["output"] != "Linux fixture 6.1" {
		t.Fatalf("exec after split=%v", next)
	}
}
