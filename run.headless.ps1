[CmdletBinding()]
param(
    [ValidateSet("setup", "start", "continue", "restart", "stop", "status", "logs", "scan")]
    [string]$Action = "setup",
    [string]$Serial = "19f8a041"
)

$ErrorActionPreference = "Stop"

$Apk = Join-Path $PSScriptRoot "build\orbitx-headless\app\outputs\apk\debug\app-debug.apk"
$Gradle = Join-Path $PSScriptRoot "android\gradlew.bat"
$HeadlessProject = Join-Path $PSScriptRoot "headless-android"
$Cli = Join-Path $PSScriptRoot "headless-android\orbitx-cli.sh"
$BaseConfig = Join-Path $PSScriptRoot "wireguard-go\orbitx.config.sh"
$LocalConfig = Join-Path $PSScriptRoot "wireguard-go\orbitx.local.config.sh"
$RemoteCli = "/data/local/tmp/orbitx-headless.sh"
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

function Start-HeadlessVpn {
    Write-Host "Configuring the saved Wi-Fi network and starting OrbitX VPN..."
    Write-Host "Applying ORBITX_UPLINK_MODE from the local config; auto falls back to cellular if Wi-Fi setup fails."
    Invoke-DeviceCli -Arguments @("vpn", "autostart")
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
        Start-HeadlessVpn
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
}
