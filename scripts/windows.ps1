[CmdletBinding()]
param(
    [ValidateSet('Run', 'Web', 'RefreshWebDiscovery', 'Prepare', 'Configure', 'Stop', 'Status', 'Doctor', 'Discover', 'Test')]
    [string]$Action = 'Run',
    [string]$Config = 'config.windows.yaml',
    [string]$Interface,
    [string]$LanAddress,
    [string]$TargetUUID,
    [string]$BootstrapIP = '',
    [ValidatePattern('^[a-f0-9]{32}$')][string]$LaunchToken,
    [int]$OwnerPID = 0,
    [switch]$OnlyOrphaned
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$repo = Split-Path -Parent $PSScriptRoot
$cache = Join-Path $repo '.cache\windows'
$runtimeFile = Join-Path $cache 'runtime.json'
$launchFile = Join-Path $cache 'launch.json'
$guard = $null
$ownsLaunch = $false
$utf8 = New-Object System.Text.UTF8Encoding($false)

function Invoke-Native([string]$Program, [string[]]$Arguments) {
    & $Program @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$Program failed with exit code $LASTEXITCODE." }
}
function Wsl-Path([string]$Path) {
    $full = [IO.Path]::GetFullPath($Path)
    if ($full -notmatch '^([A-Za-z]):\\') { throw 'The Windows launch requires a local drive path, not a UNC share.' }
    return '/mnt/' + $Matches[1].ToLowerInvariant() + '/' + $full.Substring(3).Replace('\', '/')
}
function Invoke-Linux([string[]]$Arguments) {
    Invoke-Native 'wsl.exe' (@('-d', $script:distro, '-u', 'root', '--exec') + $Arguments)
}
function Read-Runtime {
    if (!(Test-Path -LiteralPath $runtimeFile)) { throw 'Run Prepare or press F5 first to create the Windows runtime.' }
    $script:distro = (Get-Content -LiteralPath $runtimeFile -Raw | ConvertFrom-Json).distro
    if ($script:distro -notmatch '^ShairportSyncSonos-[a-f0-9]{12}$') { throw 'Invalid managed WSL distribution name in runtime.json.' }
}
function Prepare-Runtime {
    foreach ($command in @('docker.exe', 'wsl.exe')) {
        if (!(Get-Command $command -ErrorAction SilentlyContinue)) { throw "$command is required. See docs/WINDOWS.md." }
    }
    $osType = (Invoke-Native 'docker.exe' @('info', '--format', '{{.OSType}}')) -join ''
    if ($osType -ne 'linux') { throw 'Switch Docker Desktop to Linux containers first.' }
    New-Item -ItemType Directory -Force -Path $cache | Out-Null

    # Dependency changes get a new distro. Application binaries are refreshed below.
    # Include workspace location so different checkouts cannot stop each other's receiver.
    $key = $repo.ToLowerInvariant()
    foreach ($file in @('Dockerfile', 'deploy/debian.sources', 'deploy/wsl.conf')) {
        $key += [IO.File]::ReadAllText((Join-Path $repo $file))
    }
    $sha = [Security.Cryptography.SHA256]::Create()
    try { $fingerprint = ([BitConverter]::ToString($sha.ComputeHash($utf8.GetBytes($key)))).Replace('-', '').ToLowerInvariant().Substring(0, 12) }
    finally { $sha.Dispose() }
    $imageName = "shairport-sync-sonos:windows-$fingerprint"
    $iid = Join-Path $cache 'image-id.txt'
    Write-Host 'Building the pinned Linux receiver and bridge (the first build takes several minutes)...'
    Invoke-Native 'docker.exe' @('build', '--tag', $imageName, '--iidfile', $iid, $repo)
    Invoke-Native 'docker.exe' @('build', '--target', 'windows-tools', '--output', "type=local,dest=$cache/tools", $repo)
    $imageID = ([IO.File]::ReadAllText($iid)).Trim()
    if ($imageID -notmatch '^sha256:[a-f0-9]{64}$') { throw 'Docker did not return a valid image ID.' }
    $script:distro = "ShairportSyncSonos-$fingerprint"
    $existing = @(& wsl.exe --list --quiet) -replace "`0", ''
    if ($LASTEXITCODE -ne 0) { throw 'Cannot list WSL distributions. Install/update WSL 2 first.' }
    $installed = @($existing | ForEach-Object { $_.Trim() }) -contains $script:distro

    $container = $null
    try {
        $container = (& docker.exe create $imageID).Trim()
        if ($LASTEXITCODE -ne 0 -or $container -notmatch '^[a-f0-9]{64}$') { throw 'Could not create the temporary image export container.' }
        if (!$installed) {
            $tar = Join-Path $cache 'rootfs.tar'
            $install = Join-Path $env:LOCALAPPDATA "ShairportSyncSonos\$fingerprint"
            New-Item -ItemType Directory -Force -Path $install | Out-Null
            Write-Host "Importing dedicated WSL 2 runtime $script:distro..."
            Invoke-Native 'docker.exe' @('export', '--output', $tar, $container)
            Invoke-Native 'wsl.exe' @('--import', $script:distro, $install, $tar, '--version', '2')
            Remove-Item -LiteralPath $tar
        }
        # Do not overwrite a running executable or alter another live checkout.
        & wsl.exe -d $script:distro -u root --exec /usr/local/bin/bridge-windows-stop --check
        $running = $LASTEXITCODE
        if ($running -eq 0) { throw 'This Windows bridge is already running. Stop its VS Code launch before rebuilding.' }
        if ($running -ne 1) { throw "Cannot inspect runtime lock (exit $running)." }
        foreach ($file in @('bridge', 'shairport-sync', 'bridge-windows-run', 'bridge-windows-stop', 'bridge-windows-start', 'bridge-windows-watch')) {
            $local = Join-Path $cache $file
            Invoke-Native 'docker.exe' @('cp', "${container}:/usr/local/bin/$file", $local)
            Invoke-Linux @('cp', (Wsl-Path $local), "/usr/local/bin/$file")
            Invoke-Linux @('chmod', '0755', "/usr/local/bin/$file")
        }
        $dbus = Join-Path $cache 'dbus.conf'
        Invoke-Native 'docker.exe' @('cp', "${container}:/etc/bridge/dbus.conf", $dbus)
        Invoke-Linux @('cp', (Wsl-Path $dbus), '/etc/bridge/dbus.conf')
    } finally {
        if ($container -match '^[a-f0-9]{64}$') { & docker.exe rm $container | Out-Null }
    }
    [IO.File]::WriteAllText($runtimeFile, (@{ distro = $script:distro; image = $imageName } | ConvertTo-Json), $utf8)
    Assert-MirroredNetwork
    Invoke-Linux @('/usr/local/bin/bridge', 'version')
}
function Assert-Stopped {
    if (!(Test-Path -LiteralPath $runtimeFile)) { return }
    Read-Runtime
    & wsl.exe -d $script:distro -u root --exec /usr/local/bin/bridge-windows-stop --check
    if ($LASTEXITCODE -eq 0) { throw 'A bridge is already running for this workspace. Stop it before preparing another runtime.' }
    if ($LASTEXITCODE -ne 1) { throw 'Cannot check the previously prepared WSL runtime. Inspect .cache/windows/runtime.json.' }
}
function Stop-Runtime {
    $token = $LaunchToken
    if (Test-Path -LiteralPath $launchFile) {
        $launch = Get-Content -LiteralPath $launchFile -Raw | ConvertFrom-Json
        if ($OnlyOrphaned) {
            $owner = Get-Process -Id $launch.ownerPID -ErrorAction SilentlyContinue
            if ($owner -and $owner.StartTime.ToUniversalTime().ToString('o') -eq $launch.ownerStarted) {
                Write-Host 'Another active launch owns this receiver; leaving it running.'
                return
            }
            $token = $launch.token
        }
        if (!$token) { $token = $launch.token }
    } elseif ($OnlyOrphaned) { return }
    if ($token) {
        if ($token -notmatch '^[a-f0-9]{32}$') { throw 'Invalid launch token.' }
        [IO.File]::WriteAllText((Join-Path $cache "cancel-$token"), '', $utf8)
    }
    if (!(Test-Path -LiteralPath $runtimeFile)) { Write-Host 'No Windows runtime has been prepared.'; return }
    Read-Runtime
    if ($token) { Invoke-Linux @('/usr/local/bin/bridge-windows-stop', '--token', $token) }
    else { Invoke-Linux @('/usr/local/bin/bridge-windows-stop') }
}
function Get-LanInterfaces {
    $interfaces = (Invoke-Linux @('/usr/local/bin/bridge', 'interfaces')) -join "`n" | ConvertFrom-Json
    $windowsIPs = @([Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces() |
        Where-Object { $_.OperationalStatus -eq 'Up' } |
        ForEach-Object { $_.GetIPProperties().UnicastAddresses } |
        ForEach-Object { $_.Address.ToString() })
    return @($interfaces | Where-Object { $windowsIPs -contains $_.address })
}
function Discover-Rooms($Nic) {
    $rooms = @{}
    try {
        $decoded = ConvertFrom-Json -InputObject ((Invoke-Linux @('/usr/local/bin/bridge', 'discover', '--interface', $Nic.interface)) -join "`n")
        foreach ($room in $decoded) { if ($null -ne $room) { $rooms[$room.uuid] = $room } }
    } catch { Write-Warning "WSL discovery failed: $($_.Exception.Message). Trying native Windows SSDP." }
    $helper = Join-Path $cache 'tools\bridge.exe'
    # Windows and WSL can receive different SSDP replies under mirrored networking.
    # Merge both read-only views by immutable UUID; controller revalidates identity.
    if (Test-Path -LiteralPath $helper) {
        $windowsNic = [Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces() |
            Where-Object { @($_.GetIPProperties().UnicastAddresses | ForEach-Object { $_.Address.ToString() }) -contains $Nic.address } |
            Select-Object -First 1
        if ($windowsNic) {
            $native = ConvertFrom-Json -InputObject ((Invoke-Native $helper @('discover', '--interface', $windowsNic.Name)) -join "`n")
            if (@($native).Count -gt 0 -and $rooms.Count -eq 0) {
                Write-Host 'Speakers found through native Windows SSDP; WSL multicast returned no rooms. Saving a bootstrap IP; see docs/WINDOWS.md for firewall checks.'
            }
            foreach ($room in $native) { if ($null -ne $room) { $rooms[$room.uuid] = $room } }
        }
    }
    return ($rooms.Values | Sort-Object -Property name, uuid)
}
function Assert-MirroredNetwork {
    # WSL injects wslinfo on supported releases. Fail clearly on NAT or old WSL.
    $mode = ((Invoke-Linux @('/usr/bin/wslinfo', '--networking-mode')) -join '').Trim()
    if ($mode -ne 'mirrored') { throw "WSL networking is '$mode'. Enable mirrored networking using docs/WINDOWS.md; no network settings were changed." }
    if (@(Get-LanInterfaces).Count -eq 0) { throw 'No multicast-capable WSL IPv4 interface matches Windows. Check mirrored networking/VPN settings in docs/WINDOWS.md.' }
}
function Select-Entry($Items, [string]$Prompt) {
    if (@($Items).Count -eq 0) { throw "No entries available for $Prompt." }
    for ($i = 0; $i -lt $Items.Count; $i++) {
        $item = $Items[$i]
        $label = if ($item.PSObject.Properties['interface']) { "$($item.interface) - $($item.address)" } else { "$($item.name) ($($item.model))" }
        Write-Host "[$($i + 1)] $label"
    }
    $selected = Read-Host $Prompt
    $number = 0
    if (![int]::TryParse($selected, [ref]$number) -or $number -lt 1 -or $number -gt $Items.Count) { throw 'Enter one of the listed numbers and launch again.' }
    return $Items[$number - 1]
}
function Configure-Runtime {
    if (Test-Path -LiteralPath $script:configPath) {
        Write-Host "Using $script:configPath. Edit it to change the room or network."
        return
    }
    Assert-MirroredNetwork
    $nics = @(Get-LanInterfaces)
    if ($Interface -or $LanAddress) {
        $nics = @($nics | Where-Object { (!$Interface -or $_.interface -eq $Interface) -and (!$LanAddress -or $_.address -eq $LanAddress) })
        if ($nics.Count -ne 1) { throw 'Interface/LanAddress must identify exactly one mirrored LAN interface.' }
        $nic = $nics[0]
    } else {
        $nic = Select-Entry $nics 'Choose the LAN interface shared by your AirPlay source and Sonos'
    }
    if (!$TargetUUID) {
        Write-Host 'Discovering Sonos rooms (read-only; no playback will start)...'
        $rooms = @(Discover-Rooms $nic)
        if ($rooms.Count -eq 0) {
            throw 'No Sonos discovered. Check docs/WINDOWS.md, or rerun Configure with -TargetUUID RINCON_... -BootstrapIP SPEAKER_IP -Interface INTERFACE -LanAddress HOST_IP.'
        }
        $room = Select-Entry $rooms 'Choose the Sonos room to map to this receiver'
        $TargetUUID = $room.uuid
        $BootstrapIP = ([Uri]$room.location).Host
    }
    if ($TargetUUID -notmatch '^(uuid:)?RINCON_[A-Za-z0-9_]+$') { throw 'TargetUUID must be a Sonos RINCON_ UUID from discovery.' }
    if ($BootstrapIP -and $BootstrapIP -notmatch '^\d{1,3}(\.\d{1,3}){3}$') { throw 'BootstrapIP must be an IPv4 address.' }
    $state = Join-Path $repo '.windows\state'
    New-Item -ItemType Directory -Force -Path $state | Out-Null
    $yaml = [IO.File]::ReadAllText((Join-Path $repo 'config.example.yaml'))
    $yaml = $yaml.Replace('# Copy to config.yaml. Use the native Linux host''s interface and LAN address.', '# Private Windows configuration. Generated by scripts/windows.ps1.')
    $yaml = $yaml.Replace('RINCON_REPLACE_WITH_DISCOVERED_UUID', $TargetUUID.Replace('uuid:', ''))
    $yaml = $yaml.Replace('bootstrap_ip: ""', "bootstrap_ip: `"$BootstrapIP`"")
    $yaml = $yaml.Replace('interface: eth0', "interface: $($nic.interface)")
    $yaml = $yaml.Replace('lan_address: 192.168.1.10', "lan_address: $($nic.address)")
    # JSON quoted strings are also valid YAML scalars, including paths with spaces.
    $stateQuoted = ConvertTo-Json -InputObject (Wsl-Path $state) -Compress
    $yaml = $yaml.Replace('state_dir: /var/lib/bridge', "state_dir: $stateQuoted")
    [IO.File]::WriteAllText($script:configPath, $yaml, $utf8)
    Invoke-Linux @('/usr/local/bin/bridge', 'validate', '--config', (Wsl-Path $script:configPath))
    Write-Host "Saved $script:configPath. Receiver name: Sonos AirPlay Bridge; mode: classic."
}
function Check-WindowsFirewall {
    try {
        $network = ConvertFrom-Json -InputObject ((Invoke-Linux @('/usr/local/bin/bridge', 'network', '--config', (Wsl-Path $script:configPath))) -join "`n")
        Invoke-Native 'powershell.exe' @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', (Join-Path $PSScriptRoot 'windows-firewall.ps1'), '-Action', 'Check', '-LanAddress', $network.lan_address, '-AudioPort', "$($network.audio_port)")
    } catch { Write-Warning "Windows firewall diagnostics could not run: $($_.Exception.Message). Run Prepare if this runtime predates the network diagnostic command." }
}

function Update-WebDiscovery {
    $helper = Join-Path $cache 'tools\bridge.exe'
    if (!(Test-Path -LiteralPath $helper)) { throw 'Native Windows discovery helper missing. Run Prepare first.' }
    $state = Join-Path $repo '.windows\web-state'
    New-Item -ItemType Directory -Force -Path $state | Out-Null
    $addresses = @{}
    foreach ($nic in @(Get-LanInterfaces)) {
        $windowsNic = [Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces() |
            Where-Object { $_.OperationalStatus -eq 'Up' -and @($_.GetIPProperties().UnicastAddresses | ForEach-Object { $_.Address.ToString() }) -contains $nic.address } |
            Select-Object -First 1
        if (!$windowsNic) { continue }
        $raw = (Invoke-Native $helper @('discover', '--interface', $windowsNic.Name)) -join "`n"
        $discovered = ConvertFrom-Json -InputObject $raw
        foreach ($room in $discovered) {
            if ($null -eq $room) { continue }
            $address = ([Uri]$room.location).Host
            $ip = $null
            if ([Net.IPAddress]::TryParse($address, [ref]$ip) -and $ip.AddressFamily -eq 'InterNetwork') { $addresses[$ip.ToString()] = $true }
        }
    }
    $destination = Join-Path $state 'windows-discovery-seeds.json'
    # A short discovery outage must not discard previously verified bootstrap hints.
    if ($addresses.Count -eq 0 -and (Test-Path -LiteralPath $destination)) { return }
    $temporary = Join-Path $state ('.discovery-' + [Guid]::NewGuid().ToString('N'))
    try {
        [IO.File]::WriteAllText($temporary, (ConvertTo-Json -InputObject @($addresses.Keys | Sort-Object) -Compress), $utf8)
        if (Test-Path -LiteralPath $destination) { [IO.File]::Replace($temporary, $destination, [NullString]::Value) }
        else { [IO.File]::Move($temporary, $destination) }
    } finally { if (Test-Path -LiteralPath $temporary) { Remove-Item -LiteralPath $temporary } }
    Write-Host "Native Windows discovery: $($addresses.Count) Sonos device addresses available."
}

function Prepare-WebState {
    $state = Join-Path $repo '.windows\web-state'
    New-Item -ItemType Directory -Force -Path $state | Out-Null
    $compose = @('compose', '--project-name', 'sonos-airplay-vscode', '-f', (Join-Path $repo 'compose.web.yaml'), '-f', (Join-Path $repo 'compose.vscode.yaml'))
    $container = ((Invoke-Native 'docker.exe' ($compose + @('ps', '--all', '--quiet', 'bridge'))) -join '').Trim()
    if ($container -match '^[a-f0-9]{12,64}$') {
        Write-Host 'Stopping this workspace''s Docker UI preview so the LAN web runtime can use port 18080.'
        Invoke-Native 'docker.exe' ($compose + @('stop', '--timeout', '60', 'bridge'))
        if (!(Test-Path -LiteralPath (Join-Path $state 'web-config.json'))) {
            Invoke-Native 'docker.exe' @('cp', "${container}:/var/lib/bridge/.", $state)
        }
    }
    return $state
}

function Wait-WebReady {
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    while ([DateTime]::UtcNow -lt $deadline) {
        try {
            $health = Invoke-RestMethod -Uri 'http://127.0.0.1:18080/healthz' -TimeoutSec 1
            if ($health.live -eq $true) { return }
        } catch { }
        Start-Sleep -Milliseconds 250
    }
    throw 'Windows cannot reach the WSL web UI on port 18080. Check port conflicts and mirrored WSL networking.'
}

try {
    Set-Location -LiteralPath $repo
    $script:configPath = if ([IO.Path]::IsPathRooted($Config)) { [IO.Path]::GetFullPath($Config) } else { Join-Path $repo $Config }
    if ($Action -eq 'Test') {
        Invoke-Native 'docker.exe' @('build', '--target', 'test', '--tag', 'shairport-sync-sonos:test', $repo)
        exit 0
    }
    if ($Action -eq 'Stop') {
        Stop-Runtime
        exit 0
    }
    if ($Action -in @('Prepare', 'Configure', 'Run', 'Web')) {
        New-Item -ItemType Directory -Force -Path $cache | Out-Null
        try { $guard = [IO.File]::Open((Join-Path $cache 'launcher.lock'), 'OpenOrCreate', 'ReadWrite', 'None') }
        catch { throw 'Another preparation or launch is active in this workspace. Stop it first.' }
        Assert-Stopped
    }
    if ($Action -in @('Run', 'Web')) {
        if (!$LaunchToken) { $LaunchToken = [Guid]::NewGuid().ToString('N') }
        if (!$OwnerPID) { $OwnerPID = $PID }
        $owner = Get-Process -Id $OwnerPID
        [IO.File]::WriteAllText($launchFile, (@{ token = $LaunchToken; ownerPID = $OwnerPID; ownerStarted = $owner.StartTime.ToUniversalTime().ToString('o') } | ConvertTo-Json), $utf8)
        $ownsLaunch = $true
    }
    if ($Action -in @('Prepare', 'Run', 'Web')) { Prepare-Runtime } else { Read-Runtime }
    switch ($Action) {
        'Prepare' { Write-Host 'Runtime ready. Press F5 or run scripts/windows.ps1 -Action Run.' }
        'Configure' { Configure-Runtime }
        'RefreshWebDiscovery' { Update-WebDiscovery }
        'Web' {
            Assert-MirroredNetwork
            $webState = Prepare-WebState
            Update-WebDiscovery
            if (Test-Path -LiteralPath (Join-Path $cache "cancel-$LaunchToken")) { throw 'Launch was cancelled during preparation.' }
            Invoke-Linux @('/usr/local/bin/bridge-windows-start', (Wsl-Path $webState), $LaunchToken, 'web')
            Wait-WebReady
            Write-Host 'Windows web UI: http://127.0.0.1:18080'
            Write-Host 'Select your Wi-Fi/LAN address in the web UI, then Find rooms. Stop debugging to stop the bridge.'
            Invoke-Linux @('/usr/local/bin/bridge-windows-watch', $LaunchToken)
        }
        'Run' {
            Configure-Runtime
            Assert-MirroredNetwork
            Invoke-Linux @('/usr/local/bin/bridge', 'validate', '--config', (Wsl-Path $script:configPath))
            Check-WindowsFirewall
            if (Test-Path -LiteralPath (Join-Path $cache "cancel-$LaunchToken")) { throw 'Launch was cancelled during preparation.' }
            Write-Host 'Starting receiver. Stop debugging or press Ctrl+C to stop this bridge and its children.'
            Invoke-Linux @('/usr/local/bin/bridge-windows-start', (Wsl-Path $script:configPath), $LaunchToken)
            Invoke-Linux @('/usr/local/bin/bridge-windows-watch', $LaunchToken)
        }
        'Discover' {
            $nics = @(Get-LanInterfaces)
            $nic = if ($Interface) { $nics | Where-Object { $_.interface -eq $Interface } | Select-Object -First 1 } else { Select-Entry $nics 'Choose the LAN interface to search' }
            if (!$nic) { throw 'Selected interface is not a mirrored LAN interface.' }
            ConvertTo-Json -InputObject @(Discover-Rooms $nic) -Depth 5
        }
        'Doctor' {
            Check-WindowsFirewall
            Invoke-Linux @('/usr/local/bin/bridge', 'doctor', '--config', (Wsl-Path $script:configPath))
        }
        default { Invoke-Linux @('/usr/local/bin/bridge', $Action.ToLowerInvariant(), '--config', (Wsl-Path $script:configPath)) }
    }
} catch {
    Write-Host "Windows launch failed: $($_.Exception.Message)" -ForegroundColor Red
    exit 1
} finally {
    if ($ownsLaunch) {
        # Also clean up a command-line Run on Ctrl+C or watcher failure. Forced
        # debugger termination is covered separately by the post-debug task.
        try { Stop-Runtime } catch { Write-Warning "Cleanup failed: $($_.Exception.Message). Run scripts/windows.ps1 -Action Stop." }
    }
    if ($guard) { $guard.Dispose() }
}
