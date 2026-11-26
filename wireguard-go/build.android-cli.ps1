$ErrorActionPreference = "Stop"

$Ndk = if ($env:ANDROID_NDK_HOME) {
    $env:ANDROID_NDK_HOME
} else {
    Join-Path $env:LOCALAPPDATA "Android\Sdk\ndk\28.2.13676358"
}
$Compiler = Join-Path $Ndk "toolchains\llvm\prebuilt\windows-x86_64\bin\armv7a-linux-androideabi21-clang.cmd"
if (!(Test-Path $Compiler)) {
    throw "Android NDK API 21 compiler not found: $Compiler"
}

$OutputDirectory = Join-Path (Split-Path $PSScriptRoot -Parent) "build\android-cli"
New-Item -ItemType Directory -Force $OutputDirectory | Out-Null
$EnvironmentNames = @("GOOS", "GOARCH", "GOARM", "CGO_ENABLED", "CC")
$PreviousEnvironment = @{}
foreach ($name in $EnvironmentNames) {
    $PreviousEnvironment[$name] = [Environment]::GetEnvironmentVariable($name, "Process")
}
Push-Location $PSScriptRoot

try {
    $env:GOOS = "android"
    $env:GOARCH = "arm"
    $env:GOARM = "7"
    $env:CGO_ENABLED = "1"
    $env:CC = $Compiler

    go build -trimpath -o (Join-Path $OutputDirectory "orbitx-armv7") .\cmd\orbitx
    if ($LASTEXITCODE -ne 0) {
        throw "Android ARMv7 CLI build failed (exit code $LASTEXITCODE)"
    }

    Write-Host "Android ARMv7 CLI written to $OutputDirectory"
}
finally {
    Pop-Location
    foreach ($name in $EnvironmentNames) {
        $value = $PreviousEnvironment[$name]
        if ($null -eq $value) {
            Remove-Item "Env:$name" -ErrorAction SilentlyContinue
        } else {
            Set-Item "Env:$name" $value
        }
    }
}
