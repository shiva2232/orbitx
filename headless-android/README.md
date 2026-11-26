# Headless Android dongle

This is an isolated ADB-controlled path for the Android 4.4/API-19 UFI dongle.
It does not replace the Flutter Android app or the Linux executable.

The helper scans/configures Wi-Fi and runs the P2P tunnel through Android's
`VpnService`; root and `/dev/net/tun` are not required. The VPN installs only
the `10.0.0.0/24` peer route. Android requires one-time VPN approval. After
that approval and a successful `vpn autostart`, the app's boot receiver
reconnects the saved Wi-Fi network and starts the VPN after reboot. No system
init files are modified.

## One-command PowerShell runner

From the repository root, edit `wireguard-go\orbitx.local.config.sh` first.
It supplies the Wi-Fi SSID/password and security type; `ORBITX_UPLINK_MODE=auto`
enables both Wi-Fi and mobile data. Use matching pairing values on the peer.
Keep this local config private.

```powershell
.\run.headless.ps1 -Action setup
```

`setup` builds the headless APK, installs it, copies the CLI/config to the
dongle, then configures Wi-Fi/uplink and starts the VPN. The first run may
require approving Android's VPN prompt. After setup:

```powershell
.\run.headless.ps1 -Action start
.\run.headless.ps1 -Action continue
.\run.headless.ps1 -Action restart
.\run.headless.ps1 -Action stop
.\run.headless.ps1 -Action status
.\run.headless.ps1 -Action logs
.\run.headless.ps1 -Action scan
```

`start` and `continue` are equivalent. `stop` stops the VPN but leaves Wi-Fi
and mobile data enabled; it disables boot autostart until `start`/`continue` is
run again. The default ADB serial is `19f8a041`; pass `-Serial <adb-serial>` if
it changes.

## Build and configure

From the repository root in PowerShell:

```powershell
.\android\gradlew.bat -p .\headless-android assembleDebug
Copy-Item .\wireguard-go\orbitx.local.config.sh.example .\wireguard-go\orbitx.local.config.sh
```

Edit the ignored `orbitx.local.config.sh` with the Wi-Fi SSID/password and
security mode. Keep Wi-Fi and pairing secrets in that local file, not in the
tracked `orbitx.config.sh`. The checked-in VPN fallback is a demo default; set
a unique pairing hash and shared secret locally for real deployments, and use
the same values on the peer.

The ADB helper normalizes Windows CRLF config files using `/system/bin/busybox`,
which is present on the UFI target.

Install the helper and copy the config/script to the dongle:

```powershell
adb install -r .\build\orbitx-headless\app\outputs\apk\debug\app-debug.apk
adb push .\headless-android\orbitx-cli.sh /data/local/tmp/orbitx-headless.sh
adb push .\wireguard-go\orbitx.config.sh /data/local/tmp/orbitx.adb.config.sh
adb push .\wireguard-go\orbitx.local.config.sh /data/local/tmp/orbitx.adb.local.config.sh
adb shell chmod 755 /data/local/tmp/orbitx-headless.sh
adb shell chmod 600 /data/local/tmp/orbitx.adb.config.sh /data/local/tmp/orbitx.adb.local.config.sh
```

The config files contain credentials, so keep their on-device permissions
restricted and do not commit the local override.

The on-device entry point is `/data/local/tmp/orbitx-headless.sh`. Run it from
ADB or another shell with `sh /data/local/tmp/orbitx-headless.sh start`.
Use `continue`, `stop`, `status`, or `logs` as the first argument for the other
VPN actions.
The script is executable by all users; the config files stay shell-owned and
mode `600` so Wi-Fi and pairing secrets are not world-readable. After the first
VPN approval and successful autostart, the app's boot receiver reconnects and
starts the VPN without a laptop.

## Scan and connect

```powershell
adb shell sh /data/local/tmp/orbitx-headless.sh wifi-scan
adb shell sh /data/local/tmp/orbitx-headless.sh vpn autostart
```

`wifi-scan` prints visible SSIDs, security types, and signal levels. `vpn
autostart` reads the config files, saves/selects the Wi-Fi network, applies the
configured uplink mode (`auto` by default), and starts the VPN using the
configured role (`server` by default). `auto` enables Wi-Fi and mobile data; if
Wi-Fi setup fails, it reports the failure and continues with mobile data only.
Use `wifi-only` to require Wi-Fi or `mobile-only` to skip Wi-Fi setup and use the
SIM data connection.

On the first start, Android shows its VPN-consent dialog. For a screenless
device, inspect the dialog over ADB before approving it:

```powershell
adb shell uiautomator dump /sdcard/window.xml
adb shell cat /sdcard/window.xml
```

Only approve the OrbitX VPN prompt. After it is approved, boot autostart uses
the app-private saved configuration. Check status, stop (which also disables boot autostart), or view logs with:

```powershell
adb shell sh /data/local/tmp/orbitx-headless.sh vpn status
adb shell sh /data/local/tmp/orbitx-headless.sh vpn stop
adb shell sh /data/local/tmp/orbitx-headless.sh vpn logs
```

The status command reports the WireGuard handshake state, Android Wi-Fi state,
and active routes. `CONNECTED` means a recent peer handshake; `CONNECTING`
means the VPN service may be running but no recent peer handshake exists. Go
engine and WireGuard logs are available under the `OrbitXGo` logcat tag. For
live logs, run `adb logcat -v time -s OrbitXHeadlessVpn OrbitXHeadlessWifi
OrbitXHeadlessBoot OrbitXGo`.

The optional standalone Go CLI remains available, but it requires root and
kernel TUN support; the `VpnService` APK is preferred.
