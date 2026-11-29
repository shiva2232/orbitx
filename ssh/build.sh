#!/bin/sh
set -e

mkdir -p dist

echo "[1/6] Building ARMv7 SSH server..."

CGO_ENABLED=0 \
GOOS=linux \
GOARCH=arm \
GOARM=7 \
go build -trimpath -ldflags="-s -w" -o dist/sshd-armv7 .

echo "[2/6] Preparing binary..."
mv ./dist/sshd-armv7 ./dist/sshd

echo "[3/6] Stopping existing SSH server..."
adb shell '
for pid in $(/system/bin/busybox pidof sshd); do
    ppid=$(/system/bin/busybox awk "/^PPid:/ {print \$2}" /proc/$pid/status)

    echo "SSH PID: $pid"
    echo "Parent PID: $ppid"

    echo "Parent command:"
    /system/bin/busybox cat /proc/$ppid/cmdline
    echo
done
'

echo "[4/6] Uploading binary..."
adb push ./dist/sshd /data/local/tmp/sshd

echo "[5/6] Setting permissions..."
adb shell chmod 755 /data/local/tmp/sshd

echo "[6/6] Starting SSH server..."
adb shell '/system/bin/busybox nohup /data/local/tmp/sshd </dev/null >/data/local/tmp/sshd.log 2>&1 &'

sleep 10

echo "=== SSH server status ==="
adb shell 'ps | grep "[s]shd"'
adb shell 'cat /data/local/tmp/sshd.log'