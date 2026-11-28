[CmdletBinding()]
param(
    [ValidateSet("setup", "start", "continue", "restart", "stop", "status", "logs", "scan", "wifi-connect")]
    [string]$Action = "setup",
    [string]$Serial = "19f8a041",
    [string]$WifiSshHost = "192.168.100.1",
    [int]$WifiSshPort = 2222,
    [string]$WifiSshUser = "root"
)

$ErrorActionPreference = "Stop"

$Apk = Join-Path $PSScriptRoot "build\orbitx-headless\app\outputs\apk\debug\app-debug.apk"
$Gradle = Join-Path $PSScriptRoot "android\gradlew.bat"
$HeadlessProject = Join-Path $PSScriptRoot "headless-android"
$Cli = Join-Path $PSScriptRoot "headless-android\orbitx-cli.sh"
$WifiCli = Join-Path $PSScriptRoot "headless-android\wifi-on.sh"
$BaseConfig = Join-Path $PSScriptRoot "wireguard-go\orbitx.config.sh"
$LocalConfig = Join-Path $PSScriptRoot "wireguard-go\orbitx.local.config.sh"
$RemoteCli = "/data/local/tmp/orbitx-headless.sh"
$RemoteWifiCli = "/data/local/tmp/orbitx-wifi-on.sh"
$RemoteBaseConfig = "/data/local/tmp/orbitx.adb.config.sh"
$RemoteLocalConfig = "/data/local/tmp/orbitx.adb.local.config.sh"

function Invoke-Adb {
    param([Parameter(Mandatory)][string[]]$Arguments)

    & adb -s $Serial @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "adb command failed with exit code $LASTEXITCODE"
    }
}

function Invoke-DeviceCli {
    param([Parameter(Mandatory)][string[]]$Arguments)

    $adbArguments = @("shell", "sh", $RemoteCli) + $Arguments
    Invoke-Adb -Arguments $adbArguments
}

function Get-OrbitxConfig {
    $config = @{}
    foreach ($path in @($BaseConfig, $LocalConfig)) {
        if (!(Test-Path -LiteralPath $path)) {
            continue
        }
        foreach ($rawLine in Get-Content -LiteralPath $path) {
            $line = $rawLine.TrimEnd("`r").Trim()
            if ([string]::IsNullOrWhiteSpace($line) -or $line.StartsWith("#")) {
                continue
            }
            if ($line -match '^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$') {
                $key = $Matches[1]
                $val = $Matches[2].Trim()
                if (($val.StartsWith('"') -and $val.EndsWith('"')) -or ($val.StartsWith("'") -and $val.EndsWith("'"))) {
                    $val = $val.Substring(1, $val.Length - 2)
                }
                if ($val -match '^\$\{[A-Za-z_][A-Za-z0-9_]*:-(.*)\}$') {
                    $val = $Matches[1]
                }
                $config[$key] = $val
            }
        }
    }
    return $config
}

function Test-SshEndpointReachable {
    param([int]$TimeoutMs = 2000)

    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $async = $client.BeginConnect($WifiSshHost, $WifiSshPort, $null, $null)
        if (!$async.AsyncWaitHandle.WaitOne($TimeoutMs, $false)) {
            return $false
        }
        $client.EndConnect($async)
        return $true
    }
    catch {
        return $false
    }
    finally {
        $client.Dispose()
    }
}

function Connect-WifiOverSsh {
    if (!(Test-Path -LiteralPath $WifiCli)) {
        throw "Wi-Fi helper not found: $WifiCli"
    }

    $adbState = & adb -s $Serial get-state 2>$null
    if ($LASTEXITCODE -ne 0 -or ($adbState -join "").Trim() -ne "device") {
        throw "ADB device $Serial is not ready; connect USB ADB before switching the hotspot off."
    }

    $config = Get-OrbitxConfig
    $ssid = $config["ORBITX_WIFI_SSID"]
    $password = if ($config.ContainsKey("ORBITX_WIFI_PASSWORD")) { $config["ORBITX_WIFI_PASSWORD"] } else { "" }

    $endpoint = "${WifiSshUser}@${WifiSshHost}"
    $runId = [guid]::NewGuid().ToString("N")
    $remoteLog = "/data/local/tmp/orbitx-wifi-on-$runId.log"
    $sshOptions = @(
        "-o", "ConnectTimeout=10",
        "-o", "ServerAliveInterval=5",
        "-o", "ServerAliveCountMax=2"
    )
    Write-Host "Pushing the Wi-Fi helper and config to the device over USB ADB..."
    Invoke-Adb -Arguments @("push", $WifiCli, $RemoteWifiCli)
    if (Test-Path -LiteralPath $BaseConfig) {
        Invoke-Adb -Arguments @("push", $BaseConfig, $RemoteBaseConfig)
    }
    if (Test-Path -LiteralPath $LocalConfig) {
        Invoke-Adb -Arguments @("push", $LocalConfig, $RemoteLocalConfig)
    }

    Write-Host "Connecting to $endpoint over SSH (SSH may prompt for the root password)..."
    Write-Host "Connecting switches wlan0 from hotspot to client mode; the SSH session may disconnect."
    if (![string]::IsNullOrEmpty($ssid)) {
        Write-Host "Enabling Wi-Fi and connecting to ORBITX_WIFI_SSID ('$ssid') over SSH..."
        $remoteCmd = "chmod 700 $RemoteWifiCli && umask 077 && envf=/data/local/tmp/orbitx-wifi-env.`$`$ && /system/bin/busybox tr -d '\r' < $RemoteBaseConfig > `"`$envf`" && . `"`$envf`" && /system/bin/busybox tr -d '\r' < $RemoteLocalConfig > `"`$envf`" && . `"`$envf`" && rm -f `"`$envf`" && creds=/data/local/tmp/orbitx-wifi-credentials.`$`$ && /system/bin/busybox printf '%s\n%s\n' `"`$ORBITX_WIFI_SSID`" `"`$ORBITX_WIFI_PASSWORD`" > `"`$creds`" && chmod 600 `"`$creds`" && : > $remoteLog && chown 0:2000 $remoteLog && chmod 640 $remoteLog && /system/bin/busybox nohup sh $RemoteWifiCli --apply `"`$creds`" $remoteLog </dev/null >>$remoteLog 2>&1 &"
        & ssh -tt -p $WifiSshPort @sshOptions $endpoint $remoteCmd
    }
    else {
        Write-Host "ORBITX_WIFI_SSID is not set; falling back to interactive Wi-Fi prompt."
        & ssh -tt -p $WifiSshPort @sshOptions $endpoint "chmod 700 $RemoteWifiCli && sh $RemoteWifiCli --interactive $runId"
    }
    $sshExitCode = $LASTEXITCODE
    if ($sshExitCode -ne 0) {
        Write-Warning "SSH ended with exit code $sshExitCode; the hotspot switch may have dropped SSH. Checking over USB ADB."
    }

    Write-Host "Waiting for Wi-Fi association and DHCP over USB ADB..."
    $wifiLog = $null
    $logAvailable = $false
    for ($attempt = 0; $attempt -lt 18; $attempt++) {
        $wifiLog = & adb -s $Serial shell cat $remoteLog 2>$null
        $logAvailable = $LASTEXITCODE -eq 0
        $logText = $wifiLog -join "`n"
        if ($logAvailable -and ($logText -match "Wi-Fi connected with an IPv4 address|ERROR:|not found")) {
            break
        }
        if (!$logAvailable -and $sshExitCode -ne 0) {
            throw "SSH ended before the Wi-Fi worker log was available over USB ADB."
        }
        if ($attempt -lt 17) {
            Start-Sleep -Seconds 5
        }
    }
    if (!$logAvailable) {
        throw "Could not read the Wi-Fi setup log over USB ADB."
    }

    Write-Host "wlan0 interface:"
    Invoke-Adb -Arguments @("shell", "ip", "addr", "show", "wlan0")
    Write-Host "Wi-Fi setup log:"
    Write-Host $logText
    if ($logText -match "ERROR:") {
        throw "The root Wi-Fi helper reported a setup error."
    }
    if ($logText -notmatch "Wi-Fi connected with an IPv4 address") {
        throw "Wi-Fi setup did not complete successfully before the timeout."
    }
}

function Get-NodeCenter {
    param([Parameter(Mandatory)][string]$Bounds)

    if ($Bounds -match '^\[(\d+),(\d+)\]\[(\d+),(\d+)\]$') {
        $cx = [int](([int]$Matches[1] + [int]$Matches[3]) / 2)
        $cy = [int](([int]$Matches[2] + [int]$Matches[4]) / 2)
        return @($cx, $cy)
    }
    return $null
}

function Get-UiDumpXml {
    $dumpPath = "/data/local/tmp/orbitx-window.xml"
    & adb -s $Serial shell uiautomator dump $dumpPath 2>$null | Out-Null
    if ($LASTEXITCODE -ne 0) {
        return $null
    }
    $rawXml = & adb -s $Serial shell cat $dumpPath 2>$null
    if ($LASTEXITCODE -ne 0 -or !$rawXml) {
        return $null
    }
    $xmlText = $rawXml -join "`n"
    $startIdx = $xmlText.IndexOf("<")
    if ($startIdx -lt 0) {
        return $null
    }
    try {
        return [xml]$xmlText.Substring($startIdx)
    }
    catch {
        return $null
    }
}

function Approve-VpnConsentWithUiAutomator {
    Write-Host "Checking for Android VPN consent dialog via UI Automator..."
    $dumpPath = "/data/local/tmp/orbitx-window.xml"
    try {
        for ($attempt = 0; $attempt -lt 5; $attempt++) {
            $xml = Get-UiDumpXml
            if ($xml) {
                $vpnNodes = $xml.SelectNodes("//node[@package='com.android.vpndialogs']")
                if ($vpnNodes -and $vpnNodes.Count -gt 0) {
                    $checkbox = $xml.SelectSingleNode("//node[@package='com.android.vpndialogs' and @class='android.widget.CheckBox' and @checked='false']")
                    if ($checkbox -and $checkbox.bounds) {
                        $cbCenter = Get-NodeCenter -Bounds $checkbox.bounds
                        if ($cbCenter) {
                            Write-Host "Checking VPN trust checkbox at ($($cbCenter[0]), $($cbCenter[1]))..."
                            Invoke-Adb -Arguments @("shell", "input", "tap", "$($cbCenter[0])", "$($cbCenter[1])")
                            Start-Sleep -Milliseconds 500
                            $xml = Get-UiDumpXml
                        }
                    }

                    $okButton = $null
                    if ($xml) {
                        $okButton = $xml.SelectSingleNode("//node[@package='com.android.vpndialogs' and @resource-id='android:id/button1']")
                        if (!$okButton) {
                            $buttons = $xml.SelectNodes("//node[@package='com.android.vpndialogs' and @class='android.widget.Button']")
                            foreach ($btn in $buttons) {
                                if ($btn.text -match '^(OK|Allow|Accept)$') {
                                    $okButton = $btn
                                    break
                                }
                            }
                        }
                    }

                    if ($okButton -and $okButton.bounds) {
                        $btnCenter = Get-NodeCenter -Bounds $okButton.bounds
                        if ($btnCenter) {
                            Write-Host "Approving Android VPN consent prompt at ($($btnCenter[0]), $($btnCenter[1]))..."
                            Invoke-Adb -Arguments @("shell", "input", "tap", "$($btnCenter[0])", "$($btnCenter[1])")
                            Start-Sleep -Seconds 2
                            return
                        }
                    }
                }
            }
            if ($attempt -lt 4) {
                Start-Sleep -Milliseconds 1500
            }
        }
        Write-Host "No Android VPN consent prompt appeared; continuing."
    }
    finally {
        & adb -s $Serial shell rm -f $dumpPath 2>$null | Out-Null
    }
}

function Start-HeadlessVpn {
    param([switch]$ApproveVpnConsent)

    Write-Host "Configuring the saved Wi-Fi network and starting OrbitX VPN..."
    Write-Host "Applying ORBITX_UPLINK_MODE from the local config; auto falls back to cellular if Wi-Fi setup fails."
    Invoke-DeviceCli -Arguments @("vpn", "autostart")
    if ($ApproveVpnConsent) {
        Approve-VpnConsentWithUiAutomator
    }
    Invoke-DeviceCli -Arguments @("vpn", "status")
}

function Install-Headless {
    foreach ($path in @($Gradle, $Cli, $BaseConfig, $LocalConfig)) {
        if (!(Test-Path -LiteralPath $path)) {
            throw "Required file not found: $path"
        }
    }

    Write-Host "Building the headless APK..."
    & $Gradle -p $HeadlessProject assembleDebug
    if ($LASTEXITCODE -ne 0) {
        throw "Headless APK build failed with exit code $LASTEXITCODE"
    }
    if (!(Test-Path -LiteralPath $Apk)) {
        throw "APK was not produced: $Apk"
    }

    Invoke-Adb -Arguments @("wait-for-device")
    Invoke-Adb -Arguments @("install", "-r", $Apk)
    Invoke-Adb -Arguments @("push", $Cli, $RemoteCli)
    Invoke-Adb -Arguments @("push", $BaseConfig, $RemoteBaseConfig)
    Invoke-Adb -Arguments @("push", $LocalConfig, $RemoteLocalConfig)
    Invoke-Adb -Arguments @(
        "shell", "chmod", "755", $RemoteCli
    )
    Invoke-Adb -Arguments @(
        "shell", "chmod", "600", $RemoteBaseConfig, $RemoteLocalConfig
    )
}

switch ($Action) {
    "setup" {
        Install-Headless
        $config = Get-OrbitxConfig
        if ($config["ORBITX_UPLINK_MODE"] -ne "mobile-only" -and ![string]::IsNullOrEmpty($config["ORBITX_WIFI_SSID"])) {
            $wlanAddr = (& adb -s $Serial shell ip addr show wlan0 2>$null) -join "`n"
            if ($wlanAddr -match 'inet \d+\.\d+\.\d+\.\d+') {
                Write-Host "wlan0 already has an IPv4 address; skipping SSH Wi-Fi switch."
            }
            elseif (Test-SshEndpointReachable) {
                Connect-WifiOverSsh
            }
            else {
                Write-Host "SSH endpoint ${WifiSshUser}@${WifiSshHost}:$WifiSshPort is not reachable; skipping SSH Wi-Fi switch."
            }
        }
        Start-HeadlessVpn -ApproveVpnConsent
    }
    { $_ -in "start", "continue" } {
        Start-HeadlessVpn
    }
    "restart" {
        Invoke-DeviceCli -Arguments @("vpn", "stop")
        Start-HeadlessVpn
    }
    "stop" {
        Invoke-DeviceCli -Arguments @("vpn", "stop")
        Write-Host "VPN stopped. Wi-Fi and mobile data were left enabled."
    }
    "status" {
        Invoke-DeviceCli -Arguments @("vpn", "status")
    }
    "logs" {
        Invoke-DeviceCli -Arguments @("vpn", "logs")
    }
    "scan" {
        Invoke-DeviceCli -Arguments @("wifi-scan")
    }
    "wifi-connect" {
        Connect-WifiOverSsh
    }
}
