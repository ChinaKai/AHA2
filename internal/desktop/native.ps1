$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Console]::InputEncoding = [System.Text.UTF8Encoding]::new($false)
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
try {
    $line = [Console]::In.ReadLine()
    if ($null -eq $line -or $line.Length -gt 262144) { throw 'request_limit' }
    if ($line.StartsWith('dll:')) {
        $assembly = [Reflection.Assembly]::Load([Convert]::FromBase64String($line.Substring(4)))
        $assembly.GetType('AHADesktop.Native', $true).GetMethod('Serve').Invoke($null, [object[]]@('capture'))
    } else {
        $setup = $line | ConvertFrom-Json
        Add-Type -TypeDefinition $setup.source -ReferencedAssemblies @(
            'Accessibility', 'UIAutomationClient', 'UIAutomationTypes', 'WindowsBase',
            'System.Drawing', 'System.Web.Extensions'
        ) -ErrorAction Stop
        [AHADesktop.Native]::Serve($setup.lane)
    }
} catch {
    [Console]::Out.WriteLine('{"id":0,"result":{"ok":false,"error":"native_unavailable"}}')
}
