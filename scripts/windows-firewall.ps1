# Explicit administrator action only. Check/Plan never modify host policy.
[CmdletBinding(SupportsShouldProcess = $true)]
param(
    [ValidateSet('Check', 'Plan', 'Install', 'Remove')][string]$Action = 'Check',
    [Parameter(Mandatory = $true)][string]$LanAddress,
    [ValidateRange(1024, 65535)][int]$AudioPort = 8090,
    [ValidateNotNullOrEmpty()][ValidateRange(0, 15)][int[]]$EndpointSlots
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$creator = '{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}'
$prefix = 'ShairportSyncSonos'
try {
    $usingSlots = $PSBoundParameters.ContainsKey('EndpointSlots')
    if ($usingSlots -and $AudioPort -ne 8090) {
        throw 'EndpointSlots cannot be combined with a custom AudioPort; each slot uses audio port 8090 + slot.'
    }
    if ($usingSlots) {
        $slots = @($EndpointSlots | Sort-Object -Unique)
        $tcpPorts = @($slots | ForEach-Object { [string](5000 + $_); [string](8090 + $_) })
        $udpPorts = @($slots | ForEach-Object { '{0}-{1}' -f (6001 + 10 * $_), (6010 + 10 * $_) })
        $configurationArguments = '-EndpointSlots ' + ($slots -join ',')
    } else {
        $tcpPorts = @('5000', "$AudioPort")
        $udpPorts = @('6001-6010')
        $configurationArguments = "-AudioPort $AudioPort"
    }
    $ip = $null
    if (![Net.IPAddress]::TryParse($LanAddress, [ref]$ip) -or $ip.AddressFamily -ne 'InterNetwork' -or [Net.IPAddress]::IsLoopback($ip) -or $ip.Equals([Net.IPAddress]::Any)) {
        throw 'LanAddress must be the configured Windows LAN IPv4 address.'
    }
    $nic = @(Get-NetIPAddress -AddressFamily IPv4 | Where-Object { $_.IPAddress -eq $LanAddress })
    if ($nic.Count -ne 1) { throw 'LanAddress must match exactly one assigned Windows IPv4 address.' }
    $length = [int]$nic[0].PrefixLength
    if ($length -lt 8 -or $length -gt 30) { throw 'LAN subnet must have an IPv4 prefix length between 8 and 30.' }
    $bytes = $ip.GetAddressBytes()
    $maskBytes = New-Object byte[] 4
    for ($i = 0; $i -lt 4; $i++) {
        $bits = [Math]::Max(0, [Math]::Min(8, $length - 8 * $i))
        $mask = if ($bits -eq 0) { 0 } else { (255 -shl (8 - $bits)) -band 255 }
        $bytes[$i] = $bytes[$i] -band $mask
        $maskBytes[$i] = $mask
    }
    $subnet = ([Net.IPAddress]::new($bytes)).ToString() + "/$length"
    $dottedMask = ([Net.IPAddress]::new($maskBytes)).ToString()
    $rules = @(
        @{ Name = "$prefix-TCP"; DisplayName = 'Shairport Sonos AirPlay and HTTP'; Protocol = 'TCP'; LocalAddresses = @($LanAddress); LocalPorts = $tcpPorts },
        @{ Name = "$prefix-AudioUDP"; DisplayName = 'Shairport Sonos AirPlay UDP'; Protocol = 'UDP'; LocalAddresses = @($LanAddress); LocalPorts = $udpPorts },
        @{ Name = "$prefix-MDNS"; DisplayName = 'Shairport Sonos mDNS'; Protocol = 'UDP'; LocalAddresses = @($LanAddress, '224.0.0.251'); LocalPorts = @('5353') }
    )
    foreach ($rule in $rules) {
        $rule.VMCreatorId = $creator
        $rule.Direction = 'Inbound'
        $rule.Action = 'Allow'
        $rule.RemoteAddresses = @($subnet)
    }
    if ($Action -eq 'Plan') {
        $rules | ConvertTo-Json -Depth 4
        exit 0
    }
    if ($Action -eq 'Check') {
        $policy = Get-NetFirewallHyperVVMSetting -PolicyStore ActiveStore -Name $creator
        $installed = @(Get-NetFirewallHyperVRule -PolicyStore ActiveStore -VMCreatorId $creator | Where-Object { $_.Name -in $rules.Name })
        $matching = 0
        foreach ($rule in $rules) {
            $current = $installed | Where-Object { $_.Name -eq $rule.Name } | Select-Object -First 1
            if (!$current -or $current.Action -ne 'Allow' -or $current.Direction -ne 'Inbound' -or $current.Protocol -ne $rule.Protocol) { continue }
            $same = $true
            foreach ($field in @('LocalAddresses', 'LocalPorts', 'RemoteAddresses')) {
                # CIM returns subnet masks in dotted form, even when rules were
                # installed with CIDR. Compare equivalent scopes canonically.
                $actual = @($current.$field | ForEach-Object { ([string]$_).Replace("/$dottedMask", "/$length") } | Sort-Object)
                if (($actual -join ',') -ne (@($rule[$field] | Sort-Object) -join ',')) { $same = $false }
            }
            if ($same) { $matching++ }
        }
        [pscustomobject]@{
            lan_address = $LanAddress
            remote_subnet = $subnet
            default_inbound = [string]$policy.DefaultInboundAction
            app_rules_present = $installed.Count
            app_rules_matching_configuration = $matching
            required_rules = 3
            note = 'Read-only policy check, not a packet reachability test. Other allow/block rules or managed policy may apply.'
        } | ConvertTo-Json
        if ($policy.DefaultInboundAction -eq 'Block' -and $matching -lt 3) {
            Write-Warning 'WSL blocks inbound by default and bridge exceptions are missing. mDNS visibility does not prove AirPlay TCP or Sonos HTTP can connect.'
            Write-Host "From an Administrator PowerShell: .\scripts\windows-firewall.ps1 -Action Install -LanAddress $LanAddress $configurationArguments"
        }
        exit 0
    }
    $principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
    if (!$WhatIfPreference -and !$principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Install/Remove requires an Administrator PowerShell. Plan and Check do not require elevation.'
    }
    foreach ($rule in $rules) {
        $existing = Get-NetFirewallHyperVRule -Name $rule.Name -ErrorAction SilentlyContinue
        if ($existing -and ($existing.VMCreatorId -ne $creator -or $existing.DisplayName -ne $rule.DisplayName)) {
            throw "An unrelated rule uses $($rule.Name); refusing to change it."
        }
        if ($Action -eq 'Install' -and $PSCmdlet.ShouldProcess("$($rule.Name): $LanAddress from $subnet", 'Allow only specified WSL bridge ports')) {
            if ($existing) {
                # Set selects by Name OR DisplayName, unlike New which accepts
                # both. Preserve the already-validated display name on updates.
                $update = $rule.Clone()
                $update.Remove('DisplayName')
                Set-NetFirewallHyperVRule @update | Out-Null
            }
            else { New-NetFirewallHyperVRule @rule | Out-Null }
            Write-Host "Installed $($rule.Name)."
        } elseif ($Action -eq 'Remove' -and $existing -and $PSCmdlet.ShouldProcess($rule.Name, 'Remove this bridge firewall rule')) {
            Remove-NetFirewallHyperVRule -Name $rule.Name
        }
    }
    Write-Host 'Global firewall defaults and unrelated rules were preserved. Restart F5 and retry from the actual source to verify connectivity.'
} catch {
    Write-Error $_.Exception.Message -ErrorAction Continue
    exit 1
}
