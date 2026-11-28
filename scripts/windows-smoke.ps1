# Run after Prepare. Tests the same Node entry point and post-debug cleanup as F5.
# Uses only an unreachable TEST-NET target. Never controls a real Sonos device.
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
Set-Location -LiteralPath $repo
$cache = Join-Path $repo '.cache\windows'
$runtime = Get-Content (Join-Path $cache 'runtime.json') -Raw | ConvertFrom-Json
$nics = (wsl.exe -d $runtime.distro -- /usr/local/bin/bridge interfaces) | ConvertFrom-Json
$nic = $nics[0]
$configPath = Join-Path $cache 'launch-smoke.yaml'
$utf8 = New-Object System.Text.UTF8Encoding($false)
$yaml = [IO.File]::ReadAllText((Join-Path $repo 'config.example.yaml')).Replace('RINCON_REPLACE_WITH_DISCOVERED_UUID', 'RINCON_WINDOWS_SMOKE').Replace('bootstrap_ip: ""', 'bootstrap_ip: "192.0.2.1"').Replace('interface: eth0', "interface: $($nic.interface)").Replace('lan_address: 192.168.1.10', "lan_address: $($nic.address)").Replace('state_dir: /var/lib/bridge', 'state_dir: /var/lib/bridge/windows-smoke').Replace('Sonos AirPlay Bridge', 'Bridge Windows Smoke')
[IO.File]::WriteAllText($configPath, $yaml, $utf8)
$previousConfig = $env:BRIDGE_CONFIG
$launch = $null
try {
    $env:BRIDGE_CONFIG = $configPath
    $launch = Start-Process -FilePath (Get-Command node.exe).Source -ArgumentList @('scripts/windows-launch.mjs') -WorkingDirectory $repo -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $cache 'launch-smoke.stdout.log') -RedirectStandardError (Join-Path $cache 'launch-smoke.stderr.log')
    $deadline = [DateTime]::UtcNow.AddSeconds(120)
    $ready = $false
    while ([DateTime]::UtcNow -lt $deadline) {
        if ($launch.HasExited) { throw "Launcher exited prematurely: inspect .cache/windows/launch-smoke.*.log (exit $($launch.ExitCode))." }
        try {
            $status = Invoke-RestMethod -Uri 'http://127.0.0.1:8091/status' -TimeoutSec 1
            if ($status.ready) { $ready = $true; break }
        } catch { }
        Start-Sleep -Milliseconds 250
    }
    if (!$ready) { throw 'Windows localhost readiness did not arrive within 120 seconds.' }
    if ($status.target_available -or $status.receiver_connected) { throw 'Smoke test unexpectedly connected a real source or target.' }
    # Duplicate launch refusal and unrelated postDebugTask must leave this owner alive.
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Run -Config $configPath
    if ($LASTEXITCODE -eq 0) { throw 'Duplicate launch was not refused.' }
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Stop -OnlyOrphaned
    if ($LASTEXITCODE -ne 0) { throw 'Live owner check failed.' }
    $status = Invoke-RestMethod -Uri 'http://127.0.0.1:8091/status' -TimeoutSec 2
    if (!$status.ready) { throw 'Cleanup from a duplicate launch stopped the active owner.' }
    # VS Code js-debug's default Windows stop uses taskkill /F on the process tree.
    & taskkill.exe /PID $launch.Id /T /F | Out-Null
    $launch.WaitForExit()
    # The debugger must kill only the watcher. Go must remain available for an
    # ownership-aware graceful stop through the postDebugTask.
    $status = Invoke-RestMethod -Uri 'http://127.0.0.1:8091/status' -TimeoutSec 2
    if (!$status.ready) { throw 'Debugger termination killed the supervisor before graceful cleanup.' }
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Stop -OnlyOrphaned
    if ($LASTEXITCODE -ne 0) { throw 'Post-debug cleanup failed.' }
    $runtime = Get-Content (Join-Path $cache 'runtime.json') -Raw | ConvertFrom-Json
    & wsl.exe -d $runtime.distro -- /usr/local/bin/bridge-windows-stop --check
    if ($LASTEXITCODE -ne 1) { throw 'Receiver still holds its launch lock.' }
    # Test process comm values through procfs; runtime intentionally omits procps.
    $children = & wsl.exe -d $runtime.distro -- sh -c 'for f in /proc/[0-9]*/comm; do cat "$f" 2>/dev/null || true; done'
    if (@($children | Where-Object { $_ -in @('bridge', 'shairport-sync', 'avahi-daemon', 'dbus-daemon') }).Count) { throw 'Receiver children remain after stop.' }
    $owner = Get-Content (Join-Path $cache 'launch.json') -Raw | ConvertFrom-Json
    $exitStatus = & wsl.exe -d $runtime.distro -- cat "/run/bridge-launch/session-$($owner.token)/exit"
    if ($LASTEXITCODE -ne 0 -or $exitStatus -ne '0') { throw 'Bridge did not record a graceful zero exit status.' }
    Write-Host 'PASS: Windows Node launch, localhost readiness, duplicate refusal, ownership, forced debugger stop and child reaping. No real playback attempted.'
} finally {
    $env:BRIDGE_CONFIG = $previousConfig
    if ($launch -and !$launch.HasExited) { Stop-Process -Id $launch.Id -Force }
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Stop -OnlyOrphaned
}
