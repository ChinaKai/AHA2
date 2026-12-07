param([Parameter(Mandatory = $true)][string]$PlanFile, [int]$StarterPid)

$ErrorActionPreference = 'Stop'
$utf8 = New-Object System.Text.UTF8Encoding($false)

function Log-Line([string]$line) {
    [IO.File]::AppendAllText($plan.Log, $line + [Environment]::NewLine, $utf8)
}

function Quote-WindowsArgument([string]$value) {
    # Double backslashes before embedded quotes and the closing quote.
    '"' + ($value -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"'
}

if ($StarterPid -eq 0) {
    $method = 'WMI/CIM Win32_Process.Create'
    try {
        $plan = Get-Content -LiteralPath $PlanFile -Raw -Encoding UTF8 | ConvertFrom-Json
        $powerShell = Join-Path $PSHOME 'powershell.exe'
        $arguments = '-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File {0} -PlanFile {1} -StarterPid {2}' -f `
            (Quote-WindowsArgument $PSCommandPath), (Quote-WindowsArgument $PlanFile), $PID
        $tempDir = [IO.Path]::GetTempPath()

        # WMI starts the worker outside the AHA2 User task's Job Object.
        $cimUnavailable = $null
        try {
            $startup = New-CimInstance -ClassName Win32_ProcessStartup -Property @{ ShowWindow = [uint16]0 } -ClientOnly
            $created = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{
                CommandLine = (Quote-WindowsArgument $powerShell) + ' ' + $arguments
                CurrentDirectory = $tempDir
                ProcessStartupInformation = $startup
            }
        } catch {
            # Only fall back for missing cmdlets, classes or providers, or an unavailable RPC server.
            # Other invocation errors can leave the outcome of Create unknown.
            if ($_.Exception -isnot [System.Management.Automation.CommandNotFoundException] -and
                $_.Exception.StatusCode -notin @('InvalidNamespace', 'InvalidClass', 'NotFound', 'NotSupported', 'MethodNotAvailable', 'MethodNotFound') -and
                $_.FullyQualifiedErrorId -notmatch '^HRESULT 0x(800706ba|80070422|8004100e|80041010|80041011|80041012|80041013),') {
                throw
            }
            $cimUnavailable = $_.Exception.Message
        }

        if ($null -ne $cimUnavailable) {
            Log-Line ('WMI/CIM unavailable: ' + $cimUnavailable)
            $method = 'Start-Process'
            # The worker waits for this starter to exit before Inno Setup uses taskkill /T.
            $worker = Start-Process -FilePath $powerShell -ArgumentList $arguments -WindowStyle Hidden -WorkingDirectory $tempDir -PassThru
            $workerId = $worker.Id
            if (!($workerId -gt 0)) {
                throw 'No worker process ID returned.'
            }
        } elseif ($created.ReturnValue -eq 0 -and $created.ProcessId -gt 0) {
            $workerId = $created.ProcessId
        } else {
            throw "Create failed (ReturnValue=$($created.ReturnValue), ProcessId=$($created.ProcessId))."
        }
    } catch {
        # Go records this diagnostic in the job log. Write UTF-8 directly even without a console.
        $bytes = $utf8.GetBytes("$method failed: $($_.Exception.Message)" + [Environment]::NewLine)
        $stderr = [Console]::OpenStandardError()
        $stderr.Write($bytes, 0, $bytes.Length)
        exit 1
    }
    try {
        Log-Line "$method started install worker (PID=$workerId)."
    } catch {
        # The worker already exists, so the caller must leave its files in place.
        Write-Warning "Could not log $method worker PID ${workerId}: $($_.Exception.Message)"
    }
    exit 0
}

$plan = Get-Content -LiteralPath $PlanFile -Raw -Encoding UTF8 | ConvertFrom-Json
function Write-Receipt([string]$path, [string]$value) {
    $temp = "$path.$([Guid]::NewGuid().ToString('N')).tmp"
    try {
        [IO.File]::WriteAllText($temp, $value, $utf8)
        if ([IO.File]::Exists($path)) {
            [IO.File]::Replace($temp, $path, [NullString]::Value)
        } else {
            [IO.File]::Move($temp, $path)
        }
    } finally {
        [IO.File]::Delete($temp)
    }
}

$result = '0'
try {
    $starter = Get-Process -Id $StarterPid -ErrorAction SilentlyContinue
    if ($null -ne $starter -and !$starter.WaitForExit(10000)) {
        throw 'The detached launcher did not exit.'
    }
    Start-Sleep -Seconds 2
    Write-Receipt ($plan.Receipt + '.started') '1'
    Log-Line ('Inno Setup log: ' + $plan.Log + '.installer.log')
    $setup = New-Object System.Diagnostics.ProcessStartInfo
    $setup.FileName = $plan.Asset
    $setup.Arguments = $plan.Arguments
    $setup.WorkingDirectory = Split-Path -LiteralPath $plan.Asset
    $setup.UseShellExecute = $false
    $setup.CreateNoWindow = $true
    $process = [System.Diagnostics.Process]::Start($setup)
    try {
        if (!$process.WaitForExit($plan.TimeoutMillis)) {
            & (Join-Path ([Environment]::SystemDirectory) 'taskkill.exe') /PID $process.Id /T /F | Out-Null
            throw 'Inno Setup timed out.'
        }
        if ($process.ExitCode -ne 0) {
            throw "Inno Setup exited with code $($process.ExitCode)."
        }
    } finally {
        $process.Dispose()
    }
} catch {
    $result = $_.Exception.Message
    Log-Line $result
} finally {
    $jobDir = Split-Path -LiteralPath $PlanFile
    Remove-Item -LiteralPath $jobDir -Recurse -Force -ErrorAction SilentlyContinue
    $tagDir = Split-Path -LiteralPath $jobDir
    if (!(Get-ChildItem -LiteralPath $tagDir -Force -ErrorAction SilentlyContinue)) {
        Remove-Item -LiteralPath $tagDir -ErrorAction SilentlyContinue
    }
    Write-Receipt $plan.Receipt $result
}
