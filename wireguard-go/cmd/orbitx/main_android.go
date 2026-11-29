//go:build android

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/db"
	"golang.org/x/sys/unix"
	"google.golang.org/api/option"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/z/utils"
)

const androidDefaultDatabaseURL = "https://orbitx-os-default-rtdb.asia-southeast1.firebasedatabase.app"

func main() {
	mode := flag.String("m", "", "VPN mode: server or client")
	daemon := flag.Bool("daemon", false, "run the VPN in the background")
	stop := flag.Bool("stop", false, "stop the background VPN")
	status := flag.Bool("status", false, "show background VPN process status")
	pidFile := flag.String("pid-file", "/data/local/tmp/orbitx.pid", "background PID file")
	logFile := flag.String("log-file", "/data/local/tmp/orbitx.log", "background log file")
	flag.Parse()

	if *status {
		showAndroidStatus(*pidFile)
		return
	}
	if *stop {
		stopAndroidDaemon(*pidFile)
		return
	}
	if *mode == "" {
		fatal(fmt.Errorf("select VPN mode with -m server or -m client"))
	}
	if os.Geteuid() != 0 {
		fatal(fmt.Errorf("Android VPN CLI requires root; current UID is %d", os.Geteuid()))
	}
	if err := ensureAndroidTunDevice(); err != nil {
		fatal(err)
	}
	if *daemon {
		if err := startAndroidDaemon(*pidFile, *logFile); err != nil {
			fatal(err)
		}
		return
	}

	isHost, err := modeIsHost(*mode)
	if err != nil {
		fatal(err)
	}
	if err := runAndroidVPN(isHost, *pidFile); err != nil {
		fatal(err)
	}
}

func runAndroidVPN(isHost bool, pidFile string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	databaseURL := envOrDefault("ORBITX_DATABASE_URL", androidDefaultDatabaseURL)
	uuid := os.Getenv("ORBITX_UUID")
	if uuid == "" {
		return fmt.Errorf("ORBITX_UUID is required")
	}
	deviceName := envOrDefault("ORBITX_DEVICE_NAME", "orbitx-android-dongle")
	presharedSecret := os.Getenv("ORBITX_PRESHARED_SECRET")
	if presharedSecret == "" {
		return fmt.Errorf("ORBITX_PRESHARED_SECRET is required")
	}
	interfaceName := envOrDefault("ORBITX_INTERFACE", "wg0")
	filesDir := envOrDefault("ORBITX_DATA_DIR", "/data/misc/orbitx")

	if err := os.MkdirAll(filesDir, 0700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	dbClient, err := androidFirebaseClient(ctx, databaseURL)
	if err != nil {
		return err
	}
	keys := utils.NewKeyUtils(
		dbClient,
		databaseURL,
		isHost,
		deviceName,
		uuid,
		filepath.Join(filesDir, "orbitx_keys.json"),
	)
	keys.SetPresharedSecret(presharedSecret)
	if err := keys.Init(); err != nil {
		return fmt.Errorf("initialize WireGuard keys: %w", err)
	}

	tunDevice, err := tun.CreateTUN(interfaceName, 1420)
	if err != nil {
		return fmt.Errorf("create TUN interface %q: %w", interfaceName, err)
	}
	defer tunDevice.Close()

	internalIP := "10.0.0.2"
	if isHost {
		internalIP = "10.0.0.1"
	}
	if err := configureAndroidInterface(interfaceName, internalIP); err != nil {
		return err
	}

	bind := conn.NewDefaultBind()
	stdBind, ok := bind.(*conn.StdNetBind)
	if !ok {
		return fmt.Errorf("failed to create the standard UDP bind")
	}
	logger := device.NewLogger(device.LogLevelVerbose, "ORBITX: ")
	wgDevice := device.NewDevice(tunDevice, bind, logger)
	wgDevice.HandshakeInitiationAllowed = func() bool { return isHost }
	wgDevice.OnHandshakeRetry = func() {
		go keys.RefreshAfterHandshakeRetry()
	}
	if err := wgDevice.Up(); err != nil {
		return fmt.Errorf("start WireGuard device: %w", err)
	}
	defer wgDevice.Close()

	keys.OnStartVPN = func(config string) error {
		if err := wgDevice.IpcSet(config); err != nil {
			return fmt.Errorf("apply WireGuard configuration: %w", err)
		}
		fmt.Println("orbitx: WireGuard configuration updated")
		return nil
	}
	keys.OnPeerEndpointChanged = func(publicKey [32]byte) error {
		if !isHost {
			return nil
		}
		peer := wgDevice.LookupPeer(device.NoisePublicKey(publicKey))
		if peer == nil {
			return fmt.Errorf("updated peer is not configured")
		}
		return peer.SendHandshakeInitiationNow()
	}

	stunAddr, err := net.ResolveUDPAddr("udp", "stun.l.google.com:19302")
	if err != nil {
		return fmt.Errorf("resolve STUN server: %w", err)
	}
	keys.StartVPNShared(ctx, func(packet []byte) error {
		return stdBind.SendStunPacket(packet, stunAddr)
	}, func(callback func([]byte, *net.UDPAddr)) {
		stdBind.OnStunPacket = callback
	})
	keys.StartPeerListener(ctx)

	role := "client"
	if isHost {
		role = "server"
	}
	fmt.Printf("orbitx: running as %s on %s\n", role, interfaceName)
	<-ctx.Done()
	keys.GetStunClient().Stop()
	if pidFile != "" {
		_ = os.Remove(pidFile)
	}
	return nil
}

func androidFirebaseClient(ctx context.Context, databaseURL string) (*db.Client, error) {
	app, err := firebase.NewApp(ctx, &firebase.Config{DatabaseURL: databaseURL}, option.WithoutAuthentication())
	if err != nil {
		return nil, fmt.Errorf("initialize Firebase: %w", err)
	}
	database, err := app.Database(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to Firebase: %w", err)
	}
	return database, nil
}

func modeIsHost(mode string) (bool, error) {
	switch mode {
	case "server":
		return true, nil
	case "client":
		return false, nil
	default:
		return false, fmt.Errorf("invalid mode %q: use -m server or -m client", mode)
	}
}

func ensureAndroidTunDevice() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("creating /dev/net/tun requires root")
	}
	if _, err := os.Stat("/dev/net/tun"); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect /dev/net/tun: %w", err)
	}
	if err := os.MkdirAll("/dev/net", 0755); err != nil {
		return fmt.Errorf("create /dev/net: %w", err)
	}
	if err := unix.Mknod("/dev/net/tun", unix.S_IFCHR|0600, int(unix.Mkdev(10, 200))); err != nil {
		return fmt.Errorf("create /dev/net/tun (kernel TUN support may be disabled): %w", err)
	}
	return nil
}

func configureAndroidInterface(interfaceName, internalIP string) error {
	ipCommand := "/system/bin/ip"
	if _, err := os.Stat(ipCommand); err != nil {
		return fmt.Errorf("Android ip command is unavailable at %s: %w", ipCommand, err)
	}
	commands := [][]string{
		{"addr", "replace", internalIP + "/24", "dev", interfaceName},
		{"link", "set", "dev", interfaceName, "up"},
		{"route", "replace", "10.0.0.0/24", "dev", interfaceName},
	}
	for _, args := range commands {
		output, err := exec.Command(ipCommand, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("configure TUN interface %q with ip %v: %w: %s", interfaceName, args, err, strings.TrimSpace(string(output)))
		}
	}
	return nil
}

func startAndroidDaemon(pidFile, logFile string) error {
	if pid, running := readRunningPID(pidFile); running {
		return fmt.Errorf("VPN is already running with PID %d", pid)
	}
	if err := os.MkdirAll(filepath.Dir(pidFile), 0700); err != nil {
		return fmt.Errorf("create PID directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logFile), 0700); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	log, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	defer log.Close()

	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	args := make([]string, 0, len(os.Args)-1)
	for _, arg := range os.Args[1:] {
		if arg != "-daemon" && arg != "--daemon" {
			args = append(args, arg)
		}
	}
	cmd := exec.Command(executable, args...)
	cmd.Env = os.Environ()
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start VPN background process: %w", err)
	}
	pid := cmd.Process.Pid
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(pid)), 0600); err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("write PID file: %w", err)
	}
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("detach VPN process: %w", err)
	}
	fmt.Printf("orbitx: started VPN process %d; log: %s\n", pid, logFile)
	return nil
}

func showAndroidStatus(pidFile string) {
	pid, running := readRunningPID(pidFile)
	if !running {
		fmt.Println("orbitx: VPN is not running")
		return
	}
	fmt.Printf("orbitx: VPN process is running (PID %d)\n", pid)
}

func stopAndroidDaemon(pidFile string) {
	if os.Geteuid() != 0 {
		fatal(fmt.Errorf("stopping the root VPN process requires root"))
	}
	pid, running := readRunningPID(pidFile)
	if !running {
		fmt.Println("orbitx: VPN is not running")
		return
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		fatal(fmt.Errorf("stop VPN process %d: %w", pid, err))
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !processExists(pid) {
			_ = os.Remove(pidFile)
			fmt.Println("orbitx: VPN stopped")
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	fatal(fmt.Errorf("VPN process %d did not stop within 5 seconds", pid))
}

func readRunningPID(pidFile string) (int, bool) {
	content, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(content)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, processExists(pid)
}

func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "orbitx:", err)
	os.Exit(1)
}
