param([Parameter(Mandatory = $true)][string]$PlanFile, [int]$StarterPid)

$ErrorActionPreference = 'Stop'

if ($StarterPid -eq 0) {
    # Inno Setup uses taskkill /T against aha2.exe and aha2-tray.exe.
    # Leave a dead parent between AHA2 and the installer before it can run.
    $arguments = '-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
        $PSCommandPath + '" -PlanFile "' + $PlanFile + '" -StarterPid ' + $PID
    Start-Process -FilePath (Join-Path $PSHOME 'powershell.exe') -ArgumentList $arguments -WindowStyle Hidden -WorkingDirectory ([IO.Path]::GetTempPath())
    exit 0
}

$plan = Get-Content -LiteralPath $PlanFile -Raw -Encoding UTF8 | ConvertFrom-Json
$utf8 = New-Object System.Text.UTF8Encoding($false)
function Write-Receipt([string]$path, [string]$value) {
    $temp = "$path.tmp"
    [IO.File]::WriteAllText($temp, $value, $utf8)
    [IO.File]::Move($temp, $path)
}
function Log-Line([string]$line) {
    [IO.File]::AppendAllText($plan.Log, $line + [Environment]::NewLine, $utf8)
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
