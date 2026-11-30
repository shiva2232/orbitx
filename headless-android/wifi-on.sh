#!/system/bin/sh

for applet in printf nohup awk sed brctl; do
    if ! command -v "$applet" >/dev/null 2>&1 && [ -x /system/bin/busybox ]; then
        eval "$applet() { /system/bin/busybox $applet \"\$@\"; }"
    fi
done

WIFI_DIR="/data/misc/wifi"
CONF="$WIFI_DIR/wpa_supplicant.conf"
BACKUP="$WIFI_DIR/wpa_supplicant.conf.backup"
SOCKETS="$WIFI_DIR/sockets"
LOG_DIR="/data/local/tmp"

usage() {
    echo "Usage: wifi-on --interactive | --scan | -s SSID [-p PASSWORD]"
    echo "Use --interactive over SSH to scan, prompt for credentials, and connect."
    echo "For open networks, omit -p."
    exit 1
}

fail() {
    echo "ERROR: $*" >&2
    exit 1
}

run_with_timeout() {
    seconds="$1"
    shift
    timeout_help="$(/system/bin/busybox timeout --help 2>&1)"
    case "$timeout_help" in
        *"applet not found"*)
            echo "ERROR: BusyBox timeout is required for bounded Wi-Fi operations."
            return 127
            ;;
        *"[-t SECS]"*)
            /system/bin/busybox timeout -t "$seconds" "$@"
            ;;
        *"[-k KILL_SECS]"*)
            /system/bin/busybox timeout -k 2 "$seconds" "$@"
            ;;
        *)
            /system/bin/busybox timeout "$seconds" "$@"
            ;;
    esac
}

check_timeout_support() {
    timeout_help="$(/system/bin/busybox timeout --help 2>&1)"
    case "$timeout_help" in
        *"applet not found"*)
            echo "ERROR: BusyBox timeout is required for bounded Wi-Fi operations."
            return 1
            ;;
        *PROG*)
            return 0
            ;;
        *)
            echo "ERROR: Could not identify the BusyBox timeout syntax."
            return 1
            ;;
    esac
}

prepare_wifi_permissions() {
    device_uid="$(/system/bin/busybox id -u 2>/dev/null)" || fail "Could not determine effective UID."
    [ "$device_uid" = "0" ] || fail "Root is required; current UID is $device_uid."
    [ -d "$WIFI_DIR" ] || fail "$WIFI_DIR is missing."

    probe="$WIFI_DIR/.orbitx-write-test.$$"
    (umask 077; : >"$probe") 2>/dev/null ||
        fail "Cannot write to $WIFI_DIR; check root access, filesystem state, and SELinux."
    rm -f "$probe" || fail "Could not remove Wi-Fi write-test file."

    mkdir -p "$SOCKETS" || fail "Could not create $SOCKETS."
    if [ ! -e "$CONF" ]; then
        (umask 077; : >"$CONF") || fail "Could not create $CONF."
    fi
    if [ ! -e "$BACKUP" ]; then
        cp -p "$CONF" "$BACKUP" || fail "Could not back up the existing Wi-Fi configuration."
    fi
    chmod 600 "$BACKUP" || fail "Could not restrict permissions on the Wi-Fi backup."

    chown 1000:1010 "$CONF" ||
        fail "Could not set wpa_supplicant.conf owner to system:wifi (1000:1010)."
    chmod 660 "$CONF" ||
        fail "Could not set wpa_supplicant.conf mode to 660 for wpa_supplicant."
    chown 1010:1010 "$SOCKETS" ||
        fail "Could not set the control-socket directory owner to wifi:wifi (1010:1010)."
    chmod 770 "$SOCKETS" ||
        fail "Could not set the control-socket directory mode to 770."

    if command -v restorecon >/dev/null 2>&1; then
        restorecon "$CONF" || fail "restorecon failed for $CONF."
        restorecon "$SOCKETS" || fail "restorecon failed for $SOCKETS."
    fi
}

scan_wifi() {
    if ! command -v iwlist >/dev/null 2>&1; then
        echo "ERROR: iwlist is required to scan Wi-Fi networks."
        return 1
    fi

    scan_output="$(run_with_timeout 15 iwlist wlan0 scan 2>&1)"
    scan_status=$?
    if [ "$scan_status" -ne 0 ]; then
        echo "$scan_output"
        case "$scan_status" in
            124|137|143)
                echo "ERROR: Wi-Fi scan exceeded the 15-second timeout."
                ;;
        esac
        return "$scan_status"
    fi

    busybox printf '%s\n' "$scan_output" | grep -E 'Cell [0-9]+|Quality=|Encryption key:|ESSID:' ||
        echo "No visible Wi-Fi networks found."
}

read_tty_value() {
    prompt="$1"
    hidden="$2"
    [ -r /dev/tty ] || {
        echo "ERROR: interactive mode requires a terminal; connect with ssh -t."
        return 1
    }

    busybox printf '%s' "$prompt" >/dev/tty
    if [ "$hidden" = "true" ]; then
        stty -echo </dev/tty || return 1
        IFS= read -r REPLY </dev/tty
        read_status=$?
        stty echo </dev/tty || return 1
        busybox printf '\n' >/dev/tty
    else
        IFS= read -r REPLY </dev/tty
        read_status=$?
    fi
    return "$read_status"
}

validate_wifi_input() {
    [ -n "$SSID" ] || {
        echo "ERROR: SSID is required."
        return 1
    }
    case "$SSID$PASSWORD" in
        *"
"*)
            echo "ERROR: SSID/password cannot contain newlines."
            return 1
            ;;
    esac

    if [ -n "$PASSWORD" ]; then
        password_length=${#PASSWORD}
        if [ "$password_length" -lt 8 ] ||
            { [ "$password_length" -gt 63 ] && [ "$password_length" -ne 64 ]; }; then
            echo "ERROR: WPA password must be 8-63 characters or a 64-digit hex PSK."
            return 1
        fi
        if [ "$password_length" -eq 64 ]; then
            case "$PASSWORD" in
                *[!0-9a-fA-F]*)
                    echo "ERROR: A 64-character WPA PSK must be hexadecimal."
                    return 1
                    ;;
            esac
        fi
    fi
}

interactive_connect() {
    run_id="${1:-$$}"
    case "$run_id" in
        *[!A-Za-z0-9_-]*|"")
            echo "ERROR: Invalid Wi-Fi run ID."
            return 1
            ;;
    esac
    LOG_FILE="$LOG_DIR/orbitx-wifi-on-$run_id.log"

    check_timeout_support || return 1
    echo "Scanning wlan0 for visible Wi-Fi networks..."
    if ! scan_wifi; then
        echo "WARNING: Scan is unavailable; you can still enter a known SSID manually."
    fi

    read_tty_value "SSID to connect: " false || return 1
    SSID="$REPLY"
    read_tty_value "Security (wpa2/open) [wpa2]: " false || return 1
    SECURITY="${REPLY:-wpa2}"
    case "$SECURITY" in
        wpa2)
            read_tty_value "Wi-Fi password (input hidden): " true || return 1
            PASSWORD="$REPLY"
            [ -n "$PASSWORD" ] || {
                echo "ERROR: A password is required for WPA2."
                return 1
            }
            ;;
        open)
            PASSWORD=""
            ;;
        *)
            echo "ERROR: security must be wpa2 or open."
            return 1
            ;;
    esac
    validate_wifi_input || return 1

    umask 077
    credentials="/data/local/tmp/orbitx-wifi-credentials.$$"
    printf '%s\n%s\n' "$SSID" "$PASSWORD" >"$credentials" || {
        echo "ERROR: Could not write temporary Wi-Fi credentials."
        return 1
    }
    chmod 600 "$credentials" || {
        rm -f "$credentials"
        echo "ERROR: Could not restrict temporary credential permissions."
        return 1
    }
    command -v nohup >/dev/null 2>&1 || {
        rm -f "$credentials"
        echo "ERROR: nohup is required to keep Wi-Fi setup running after SSH disconnects."
        return 1
    }

    : >"$LOG_FILE" || {
        rm -f "$credentials"
        echo "ERROR: Could not create the Wi-Fi setup log."
        return 1
    }
    chown 0:2000 "$LOG_FILE" || {
        rm -f "$credentials" "$LOG_FILE"
        echo "ERROR: Could not grant the ADB shell read access to the Wi-Fi setup log."
        return 1
    }
    chmod 640 "$LOG_FILE" || {
        rm -f "$credentials" "$LOG_FILE"
        echo "ERROR: Could not set Wi-Fi setup log permissions to 640."
        return 1
    }
    nohup "$0" --apply "$credentials" "$LOG_FILE" </dev/null >>"$LOG_FILE" 2>&1 &
    echo "Wi-Fi setup started in the background. The hotspot and this SSH connection may disconnect."
    echo "Use USB ADB to check wlan0 and $LOG_FILE."
}

SSID=""
PASSWORD=""

case "${1:-}" in
    --scan)
        scan_wifi
        exit $?
        ;;
    --interactive)
        interactive_connect "${2:-}"
        exit $?
        ;;
    --apply)
        credentials="${2:-}"
        LOG_FILE="${3:-}"
        [ -r "$credentials" ] || {
            echo "ERROR: Temporary Wi-Fi credentials are unavailable."
            exit 1
        }
        case "$LOG_FILE" in
            "$LOG_DIR"/orbitx-wifi-on-*.log) ;;
            *)
                echo "ERROR: Invalid Wi-Fi setup log path."
                exit 1
                ;;
        esac
        {
            IFS= read -r SSID
            IFS= read -r PASSWORD
        } <"$credentials"
        read_status=$?
        rm -f "$credentials"
        [ "$read_status" -eq 0 ] || {
            echo "ERROR: Could not read temporary Wi-Fi credentials."
            exit 1
        }
        ;;
    *)
        while getopts "s:p:" opt; do
            case "$opt" in
                s) SSID="$OPTARG" ;;
                p) PASSWORD="$OPTARG" ;;
                *) usage ;;
            esac
        done
        ;;
esac

validate_wifi_input || exit 1
check_timeout_support || exit 1

# Escape values for wpa_supplicant's quoted configuration syntax.
escape_config() {
    busybox printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

SSID_ESC=$(escape_config "$SSID")
PASS_ESC=$(escape_config "$PASSWORD")

if [ -n "$PASSWORD" ]; then
    if [ ${#PASSWORD} -eq 64 ]; then
        KEY_CONFIG="    psk=$PASSWORD"
    else
        KEY_CONFIG="    psk=\"$PASS_ESC\""
    fi
else
    KEY_CONFIG="    key_mgmt=NONE"
fi

echo "[1/5] Preparing Wi-Fi configuration and permissions..."
prepare_wifi_permissions

if ! cat >"$CONF" <<EOF
ctrl_interface=$SOCKETS
update_config=1
ap_scan=1
disable_scan_offload=1
p2p_disabled=1
p2p_no_group_iface=1

network={
    ssid="$SSID_ESC"
$KEY_CONFIG
}
EOF
then
    fail "Could not write $CONF; verify root and SELinux permissions."
fi

live_pids() {
    ps | grep "$1" | awk '$8 != "Z" {print $2}'
}

echo "[2/5] Stopping hotspot..."

setprop ctl.stop hostapd || echo "WARNING: Could not request hostapd stop."

# The currently running hostapd may have been started outside init.
for PID in $(live_pids '[h]ostapd'); do
    kill "$PID" 2>/dev/null || echo "WARNING: Could not signal hostapd process $PID."
done
elapsed=0
while [ -n "$(live_pids '[h]ostapd')" ]; do
    [ "$elapsed" -lt 10 ] || fail "hostapd did not stop within 10 seconds."
    sleep 1
    elapsed=$((elapsed + 1))
done

sleep 2

echo "[3/5] Switching wlan0 to client mode..."

/system/bin/busybox killall -9 dhcpcd 2>/dev/null || true
rm -f /data/misc/dhcp/dhcpcd-wlan0.pid

# wlan0 was previously attached to bridge1 for hotspot operation.
if command -v brctl >/dev/null 2>&1; then
    brctl delif bridge1 wlan0 2>/dev/null
fi

ifconfig wlan0 up || fail "Could not bring wlan0 up."

echo "[4/5] Starting wpa_supplicant..."

setprop ctl.stop wpa_supplicant || echo "WARNING: Could not request wpa_supplicant stop."
for PID in $(live_pids '[w]pa_supplicant'); do
    kill "$PID" 2>/dev/null || echo "WARNING: Could not signal wpa_supplicant process $PID."
done
elapsed=0
while [ -n "$(live_pids '[w]pa_supplicant')" ]; do
    [ "$elapsed" -lt 10 ] || fail "Existing wpa_supplicant did not stop within 10 seconds."
    sleep 1
    elapsed=$((elapsed + 1))
done
sleep 1
setprop ctl.start wpa_supplicant || fail "Could not request wpa_supplicant start."

supplicant_ready=false
elapsed=0
while [ "$elapsed" -lt 15 ]; do
    if [ -n "$(live_pids '[w]pa_supplicant')" ]; then
        supplicant_ready=true
        break
    fi
    sleep 1
    elapsed=$((elapsed + 1))
done
if [ "$supplicant_ready" != "true" ]; then
    fail "wpa_supplicant did not start within 15 seconds; inspect Android logcat."
fi

# Bringing up wlan0 after wpa_supplicant starts clears INTERFACE_DISABLED on Qualcomm drivers.
sleep 1
ifconfig wlan0 up || fail "Could not bring wlan0 up after starting wpa_supplicant."

# Association must be stable; a single LOWER_UP sample is not sufficient on
# this Qualcomm driver. Prefer the supplicant state when wpa_cli is available.
echo "Waiting for stable Wi-Fi association (up to 45 seconds)..."
associated=false
if command -v wpa_cli >/dev/null 2>&1; then
    completed_samples=0
    elapsed=0
    while [ "$elapsed" -lt 45 ]; do
        supplicant_status="$(run_with_timeout 3 wpa_cli -p "$SOCKETS" -i wlan0 status 2>&1)"
        case "$supplicant_status" in
            *"wpa_state=COMPLETED"*)
                completed_samples=$((completed_samples + 1))
                ;;
            *)
                completed_samples=0
                ;;
        esac
        if [ "$completed_samples" -ge 3 ]; then
            associated=true
            break
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
else
    echo "wpa_cli unavailable; checking carrier stability instead."
    stable_samples=0
    elapsed=0
    while [ "$elapsed" -lt 45 ]; do
        if command -v ip >/dev/null 2>&1; then
            link_status="$(ip link show wlan0 2>&1)"
        else
            link_status="$(ifconfig wlan0 2>&1)"
        fi

        case "$link_status" in
            *LOWER_UP*)
                stable_samples=$((stable_samples + 1))
                ;;
            *)
                stable_samples=0
                if ! echo "$link_status" | grep -q '<[^>]*UP'; then
                    ifconfig wlan0 up >/dev/null 2>&1
                fi
                ;;
        esac

        # If wireless-tools is present, reject an explicitly unassociated AP.
        # Some Android builds do not include iwconfig, so carrier stability
        # remains the fallback on those builds.
        if [ "$stable_samples" -gt 0 ] && command -v iwconfig >/dev/null 2>&1; then
            wireless_status="$(iwconfig wlan0 2>&1)"
            case "$wireless_status" in
                *"Not-Associated"*|*"Access Point: 00:00:00:00:00:00"*)
                    stable_samples=0
                    ;;
            esac
        fi

        if [ "$stable_samples" -ge 5 ]; then
            associated=true
            break
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
fi

if [ "$associated" != "true" ]; then
    echo "Last supplicant/link status:"
    if [ -n "${supplicant_status:-}" ]; then
        echo "$supplicant_status"
    fi
    if [ -n "${link_status:-}" ]; then
        echo "$link_status"
    fi
    fail "Wi-Fi association did not become stable within 45 seconds; check SSID, password, and signal."
fi

# Give the firmware/driver a short settling period after association.
sleep 3

get_wlan_status() {
    if command -v ip >/dev/null 2>&1; then
        ip addr show wlan0 2>&1
    else
        ifconfig wlan0 2>&1
    fi
}

has_wlan_ipv4() {
    echo "$1" | grep -E 'inet (addr:)?[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+' | grep -vq '0\.0\.0\.0'
}

wait_for_wlan_ipv4() {
    wait_seconds="$1"
    elapsed=0
    while [ "$elapsed" -lt "$wait_seconds" ]; do
        current_status="$(get_wlan_status)"
        if has_wlan_ipv4 "$current_status"; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

echo "[5/5] Requesting DHCP with link checks and recovery..."
ifconfig wlan0 up || fail "Could not keep wlan0 up before DHCP."

if [ ! -x /system/bin/dhcpcd ] && ! command -v netcfg >/dev/null 2>&1; then
    fail "Neither /system/bin/dhcpcd nor netcfg is available."
fi

dhcp_success=false
dhcp_attempt=1
max_dhcp_attempts=4
while [ "$dhcp_attempt" -le "$max_dhcp_attempts" ]; do
    echo "DHCP attempt $dhcp_attempt/$max_dhcp_attempts..."

    # Do not ask DHCP to transmit while the driver reports carrier down.
    link_ready=false
    stable_samples=0
    link_wait=0
    while [ "$link_wait" -lt 15 ]; do
        if command -v ip >/dev/null 2>&1; then
            link_status="$(ip link show wlan0 2>&1)"
        else
            link_status="$(ifconfig wlan0 2>&1)"
        fi
        case "$link_status" in
            *LOWER_UP*) stable_samples=$((stable_samples + 1)) ;;
            *) stable_samples=0 ;;
        esac
        if [ "$stable_samples" -ge 3 ]; then
            link_ready=true
            break
        fi
        sleep 1
        link_wait=$((link_wait + 1))
    done

    if [ "$link_ready" != "true" ]; then
        echo "Wi-Fi carrier is down; waiting before DHCP retry."
    else
        if [ -x /system/bin/dhcpcd ]; then
            run_with_timeout 35 /system/bin/dhcpcd -AKL wlan0
            dhcp_status=$?
        else
            run_with_timeout 35 netcfg wlan0 dhcp
            dhcp_status=$?
        fi

        if [ "$dhcp_status" -eq 0 ] && wait_for_wlan_ipv4 15; then
            dhcp_success=true
            break
        fi
        echo "DHCP attempt $dhcp_attempt did not obtain an IPv4 address (exit=$dhcp_status)."
        current_status="$(get_wlan_status)"
        echo "$current_status"
    fi

    if [ "$dhcp_attempt" -lt "$max_dhcp_attempts" ]; then
        # Stop only the wlan0 DHCP client before retrying; leave RNDIS alone.
        if [ -x /system/bin/dhcpcd ]; then
            /system/bin/dhcpcd -k wlan0 >/dev/null 2>&1 || true
        fi
        rm -f /data/misc/dhcp/dhcpcd-wlan0.pid
        ifconfig wlan0 up >/dev/null 2>&1
        retry_delay=$((dhcp_attempt * 2))
        echo "Retrying DHCP in ${retry_delay}s..."
        sleep "$retry_delay"
    fi
    dhcp_attempt=$((dhcp_attempt + 1))
done

if [ "$dhcp_success" != "true" ]; then
    fail "DHCP failed after $max_dhcp_attempts attempts; Wi-Fi association may be unstable or the router may not be responding."
fi

interface_status="$(get_wlan_status)"
echo "Waiting for IPv4 configuration to settle..."
sleep 2
interface_status="$(get_wlan_status)"
echo "$interface_status"
if ! has_wlan_ipv4 "$interface_status"; then
    fail "DHCP reported success but wlan0 has no usable IPv4 address."
fi

echo
echo "Wi-Fi connected with an IPv4 address."