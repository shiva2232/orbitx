$ErrorActionPreference = "Stop"

$Ndk = "C:\Users\vsiva\AppData\Local\Android\Sdk\ndk\28.2.13676358"
$Compiler = Join-Path $Ndk "toolchains\llvm\prebuilt\windows-x86_64\bin\armv7a-linux-androideabi21-clang.cmd"
$OutputDirectory = Join-Path (Split-Path $PSScriptRoot -Parent) "build\android-headless"
$OutputLibrary = Join-Path $OutputDirectory "libvpnengine.so"
$JniDirectory = Join-Path (Split-Path $PSScriptRoot -Parent) "headless-android\app\src\main\jniLibs\armeabi-v7a"

if (!(Test-Path -LiteralPath $Compiler)) {
    throw "Android NDK compiler not found: $Compiler"
}
New-Item -ItemType Directory -Force -Path $OutputDirectory, $JniDirectory | Out-Null

$EnvironmentNames = @("GOOS", "GOARCH", "CGO_ENABLED", "GO111MODULE", "CC")
$PreviousEnvironment = @{}
foreach ($Name in $EnvironmentNames) {
    $PreviousEnvironment[$Name] = [Environment]::GetEnvironmentVariable($Name, "Process")
}

try {
    $env:GOOS = "android"
    $env:GOARCH = "arm"
    $env:CGO_ENABLED = "1"
    $env:GO111MODULE = "on"
    $env:CC = $Compiler
    Push-Location $PSScriptRoot
    try {
        go build -v -buildmode=c-shared -o $OutputLibrary .
        if ($LASTEXITCODE -ne 0) {
            throw "Android VPN engine build failed (exit code $LASTEXITCODE)"
        }
    } finally {
        Pop-Location
    }
    Copy-Item -LiteralPath $OutputLibrary -Destination (Join-Path $JniDirectory "libvpnengine.so") -Force
} finally {
    foreach ($Name in $EnvironmentNames) {
        [Environment]::SetEnvironmentVariable($Name, $PreviousEnvironment[$Name], "Process")
    }
}
