package selfupdate

import (
	"os"
	"strings"
	"testing"
)

func TestWindowsInstallerLaunchContract(t *testing.T) {
	for _, file := range []struct {
		name string
		want []string
	}{
		{"installer_windows.go", []string{"HideWindow:    true", "windows.CREATE_NO_WINDOW", "cmd.CombinedOutput()", "appendLog(job.log,"}},
		{"install_windows.ps1", []string{
			"New-CimInstance -ClassName Win32_ProcessStartup -Property @{ ShowWindow = [uint16]0 } -ClientOnly",
			"Invoke-CimMethod -ClassName Win32_Process -MethodName Create",
			"$created.ReturnValue -eq 0 -and $created.ProcessId -gt 0",
			"Join-Path $PSHOME 'powershell.exe'",
			"(Quote-WindowsArgument $PSCommandPath), (Quote-WindowsArgument $PlanFile)",
			"CurrentDirectory = $tempDir",
			"if ($null -ne $cimUnavailable)",
			"-WindowStyle Hidden -WorkingDirectory $tempDir -PassThru",
			"exit 1",
			"[IO.File]::Replace($temp, $path, [NullString]::Value)",
		}},
	} {
		data, err := os.ReadFile(file.name)
		if err != nil {
			t.Fatal(err)
		}
		source := string(data)
		if strings.Contains(source, "CREATE_BREAKAWAY_FROM_JOB") {
			t.Errorf("%s requests breakaway from the scheduled task's Job Object", file.name)
		}
		for _, want := range file.want {
			if !strings.Contains(source, want) {
				t.Errorf("%s missing %q", file.name, want)
			}
		}
	}
}
