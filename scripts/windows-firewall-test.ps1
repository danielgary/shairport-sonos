# Off-device tests. All network/firewall commands are mocked; no policy is changed.
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$firewallScript = Join-Path $PSScriptRoot 'windows-firewall.ps1'
$testState = [pscustomobject]@{ InstalledRules = @(); MutationCalls = 0 }

function Get-NetIPAddress {
    param([string]$AddressFamily)
    if ($AddressFamily -ne 'IPv4') { throw 'Unexpected address family.' }
    [pscustomobject]@{ IPAddress = '192.0.2.10'; PrefixLength = 24 }
}
function Get-NetFirewallHyperVVMSetting {
    param([string]$PolicyStore, [string]$Name)
    [pscustomobject]@{ DefaultInboundAction = 'Block' }
}
function Get-NetFirewallHyperVRule {
    param([string]$PolicyStore, [string]$VMCreatorId)
    $testState.InstalledRules
}
function New-NetFirewallHyperVRule { $testState.MutationCalls++; throw 'Unexpected firewall mutation.' }
function Set-NetFirewallHyperVRule { $testState.MutationCalls++; throw 'Unexpected firewall mutation.' }
function Remove-NetFirewallHyperVRule { $testState.MutationCalls++; throw 'Unexpected firewall mutation.' }

function Assert-Equal($Actual, $Expected, [string]$Message) {
    if (($Actual -join ',') -cne ($Expected -join ',')) {
        throw "$Message Expected [$($Expected -join ',')], got [$($Actual -join ',')]."
    }
}
function Read-Plan([hashtable]$Options) {
    $json = & $firewallScript -Action Plan -LanAddress '192.0.2.10' @Options
    if ($LASTEXITCODE -ne 0) { throw 'Plan failed.' }
    @($json | ConvertFrom-Json)
}
function Assert-Ports($Rules, $TCP, $UDP) {
    Assert-Equal $Rules.Count 3 'Rule count changed.'
    Assert-Equal ($Rules | Where-Object Name -eq 'ShairportSyncSonos-TCP').LocalPorts $TCP 'TCP ports differ.'
    Assert-Equal ($Rules | Where-Object Name -eq 'ShairportSyncSonos-AudioUDP').LocalPorts $UDP 'UDP ports differ.'
    Assert-Equal ($Rules | Where-Object Name -eq 'ShairportSyncSonos-MDNS').LocalPorts @('5353') 'mDNS port changed.'
    foreach ($rule in $Rules) {
        Assert-Equal $rule.RemoteAddresses @('192.0.2.0/24') 'Remote subnet changed.'
    }
}
function Assert-Rejected([hashtable]$Options, [string]$Message) {
    $rejected = $false
    try {
        $null = & $firewallScript -Action Plan -LanAddress '192.0.2.10' @Options 2>&1
        $rejected = $LASTEXITCODE -ne 0
    } catch {
        $rejected = $true
    }
    if (!$rejected) { throw "Invalid configuration was accepted: $Message" }
}

$default = Read-Plan @{}
Assert-Ports $default @('5000', '8090') @('6001-6010')
$custom = Read-Plan @{ AudioPort = 9090 }
Assert-Ports $custom @('5000', '9090') @('6001-6010')
$slots = Read-Plan @{ EndpointSlots = @(15, 0, 3, 3) }
Assert-Ports $slots @('5000', '8090', '5003', '8093', '5015', '8105') @('6001-6010', '6031-6040', '6151-6160')
$singleSlot = Read-Plan @{ EndpointSlots = @(4) }
Assert-Ports $singleSlot @('5004', '8094') @('6041-6050')
Assert-Rejected @{ EndpointSlots = @(-1) } 'negative slot'
Assert-Rejected @{ EndpointSlots = @(0, 16) } 'slot above 15'
Assert-Rejected @{ EndpointSlots = @() } 'empty explicit slot list'
Assert-Rejected @{ EndpointSlots = @(0, 3); AudioPort = 9090 } 'custom AudioPort combined with slots'

# Check must compare the same explicit slot scope and perform no writes.
$testState.InstalledRules = $slots
$checkJSON = & $firewallScript -Action Check -LanAddress '192.0.2.10' -EndpointSlots 0,3,15
if ($LASTEXITCODE -ne 0) { throw 'Check failed.' }
$check = $checkJSON | ConvertFrom-Json
Assert-Equal $check.app_rules_matching_configuration 3 'Check did not match the slot plan.'
Assert-Equal $testState.MutationCalls 0 'Plan or Check mutated firewall policy.'
Write-Host 'PASS: default/custom single-room plans, exact noncontiguous slot ports, validation, and read-only Check.'
