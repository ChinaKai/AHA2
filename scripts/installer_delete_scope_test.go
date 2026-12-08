package scripts

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

// TestInstallerInstallDeleteStaysInsideTheInstallScope guards the upgrade
// cleanup added for task-314: removing the retired {app}\agent-proxy directory
// is useful, but an [InstallDelete] entry with a broader or relative Name would
// delete files Inno never installed. Every entry must stay under {app} or
// {group}.
func TestInstallerInstallDeleteStaysInsideTheInstallScope(t *testing.T) {
	content, err := os.ReadFile(filepath.Join(repoRoot(t), "installer", "windows", "AHA2.iss"))
	if err != nil {
		t.Fatal(err)
	}
	section := installerSection(t, string(content), "[InstallDelete]")
	if !strings.Contains(section, `Type: filesandordirs; Name: "{app}\agent-proxy"`) {
		t.Fatal("InstallDelete no longer removes the retired {app}\\agent-proxy directory")
	}
	entries := 0
	for _, line := range strings.Split(section, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if !strings.HasPrefix(line, "Type:") {
			continue
		}
		entries++
		name, ok := installerEntryName(line)
		if !ok {
			t.Fatalf("InstallDelete entry has no Name: %q", line)
		}
		if !strings.HasPrefix(name, `{app}\`) && !strings.HasPrefix(name, `{group}\`) {
			t.Fatalf("InstallDelete entry escapes the install scope: %q", line)
		}
		if strings.Contains(name, `..`) {
			t.Fatalf("InstallDelete entry contains a parent reference: %q", line)
		}
	}
	if entries == 0 {
		t.Fatal("InstallDelete section is empty")
	}
}

func TestInstallerUninstallScopesProcessAndTaskCleanup(t *testing.T) {
	content := windowsInstallerSource(t)
	uninstall := installerRoutine(t, content, "procedure CurUninstallStepChanged(")
	requireInstallerOrder(t, uninstall, "if CurUninstallStep = usUninstall then", "RemoveAHA2UserTask();", "StopUninstallUserProcesses();")
	if strings.Contains(uninstall, "StopInstalledUserProcesses") || strings.Contains(uninstall, "StopAHA2UserTask") {
		t.Fatal("uninstall must use path-scoped cleanup instead of the upgrade routines")
	}

	scope := installerRoutine(t, content, "function RunAppScopedPowerShell(")
	requireInstallerOrder(t, scope, "ExpandConstant('{app}')", "[IO.Path]::GetFullPath($path)", "$prefix=$app+[char]92;", ".StartsWith($prefix,[StringComparison]::OrdinalIgnoreCase)")

	processes := installerRoutine(t, content, "procedure StopUninstallUserProcesses(")
	requireInstallerOrder(t, processes, "RunAppScopedPowerShell(", "Win32_Process", "if(!(Test-AppPath $item.ExecutablePath)){continue}", "Stop-Process -Id $item.ProcessId")
	if strings.Contains(processes, "taskkill") {
		t.Fatal("uninstall must inspect each executable path before stopping its process")
	}

	task := installerRoutine(t, content, "procedure RemoveAHA2UserTask(")
	requireInstallerOrder(t, task, "RunAppScopedPowerShell(", "Get-ScheduledTask", "$action.Execute", "if(!(Test-AppPath $exe)", "$action.Arguments",
		"!(Test-AppPath $server[0].Groups[1].Value)){exit 4}", "Disable-ScheduledTask -InputObject $task", "Stop-ScheduledTask -InputObject $task", "Unregister-ScheduledTask -InputObject $task", "4: Log('Skipped")
	if strings.Contains(task, "RunScheduledTask") || strings.Contains(task, "StopAHA2UserTask") {
		t.Fatal("uninstall task removal must be guarded by the scheduled action path")
	}
}

func TestInstallerUninstallProtectsSharedInstallState(t *testing.T) {
	content := windowsInstallerSource(t)
	init := installerRoutine(t, content, "function InitializeUninstall(")
	requireInstallerOrder(t, init, "RegKeyExists(HKCU, AHA2UninstallKey)", "RegQueryStringValue(HKCU, AHA2UninstallKey, 'Inno Setup: App Path', RegisteredApp)",
		"CompareText(AddBackslash(ExpandFileName(RegisteredApp))", "AddBackslash(ExpandFileName(ExpandConstant('{app}')))) = 0")
	files := installerSection(t, content, "[Files]")
	for _, source := range []string{"SourceFeishuPlugin", "SourceFeishuManifest"} {
		marker := "Source: \"{#" + source + "}\";"
		_, entry, found := strings.Cut(files, marker)
		line, _, _ := strings.Cut(entry, "\n")
		if !found || !strings.Contains(line, "uninsneveruninstall") {
			t.Errorf("%s must be preserved in the shared data directory", source)
		}
	}
}

func TestInstallerPowerShellPathBoundaryOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows PowerShell and Windows path normalization")
	}
	scope := installerRoutine(t, windowsInstallerSource(t), "function RunAppScopedPowerShell(")
	scope, _, _ = strings.Cut(scope, "  Result := -1;")
	var script strings.Builder
	script.WriteString("$ErrorActionPreference='Stop';")
	for _, line := range strings.Split(scope, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "'$app=Get-NormalizedPath"):
			script.WriteString("$app=Get-NormalizedPath 'C:\\AHA2\\';if(!$app){exit 1};")
		case strings.HasPrefix(line, "'"):
			fragment := strings.TrimSuffix(strings.TrimSuffix(line[1:], " +"), ";")
			script.WriteString(strings.ReplaceAll(strings.TrimSuffix(fragment, "'"), "''", "'"))
		}
	}
	script.WriteString("\n")
	for _, tc := range []struct {
		path string
		want string
	}{
		{"C:\\AHA2\\aha2.exe", "true"},
		{"c:/aha2/bin/../aha2-tray.exe", "true"},
		{"C:\\AHA2\\node\\node.exe", "true"},
		{"C:\\AHA2-other\\aha2.exe", "false"},
		{"C:\\AHA2\\..\\AHA2-new\\aha2.exe", "false"},
		{"C:aha2.exe", "false"},
		{"", "false"},
	} {
		script.WriteString("if((Test-AppPath '" + tc.path + "') -ne $" + tc.want + "){throw 'Unexpected scope for " + tc.path + "'}\n")
	}
	var command []byte
	for _, code := range utf16.Encode([]rune(script.String())) {
		command = append(command, byte(code), byte(code>>8))
	}
	output, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(command)).CombinedOutput()
	if err != nil {
		t.Fatalf("path filter: %v\n%s", err, output)
	}
}

func windowsInstallerSource(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(repoRoot(t), "installer", "windows", "AHA2.iss"))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func installerRoutine(t *testing.T, content, signature string) string {
	t.Helper()
	_, routine, found := strings.Cut(strings.ReplaceAll(content, "\r\n", "\n"), signature)
	body, _, closed := strings.Cut(routine, "\nend;")
	if !found || !closed {
		t.Fatalf("missing installer routine %s", signature)
	}
	return body
}

func requireInstallerOrder(t *testing.T, content string, markers ...string) {
	t.Helper()
	for _, marker := range markers {
		_, tail, found := strings.Cut(content, marker)
		if !found {
			t.Fatalf("missing or out-of-order installer code: %q", marker)
		}
		content = tail
	}
}

// installerSection returns the body of an Inno Setup section up to the next
// section header.
func installerSection(t *testing.T, content, header string) string {
	t.Helper()
	start := strings.Index(content, header)
	if start < 0 {
		t.Fatalf("section not found: %s", header)
	}
	body := content[start+len(header):]
	if next := strings.Index(body, "\n["); next >= 0 {
		body = body[:next]
	}
	return body
}

// installerEntryName extracts the quoted Name parameter from one entry line.
func installerEntryName(line string) (string, bool) {
	const marker = `Name: "`
	start := strings.Index(line, marker)
	if start < 0 {
		return "", false
	}
	rest := line[start+len(marker):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}
