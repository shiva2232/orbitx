package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"orbitx.local/headless"
)

const (
	remoteWifiCli = "/data/local/tmp/orbitx-wifi-on.sh"
	remoteLogDir  = "/data/local/tmp"
)

var (
	envAssignRe  = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)
	defaultValRe = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*:-(.*)\}$`)
)

func main() {
	host := flag.String("host", envOrDefault("ORBITX_SSH_HOST", "192.168.100.1"), "Dongle SSH host")
	port := flag.Int("port", envIntOrDefault("ORBITX_SSH_PORT", 2222), "Dongle SSH port")
	user := flag.String("user", envOrDefault("ORBITX_SSH_USER", "root"), "Dongle SSH user")
	sshPass := flag.String("ssh-pass", os.Getenv("ORBITX_SSH_PASSWORD"), "Dongle SSH password (prompted if empty)")
	ssid := flag.String("ssid", "", "Target Wi-Fi SSID (defaults to ORBITX_WIFI_SSID)")
	wifiPass := flag.String("password", "", "Target Wi-Fi password (defaults to ORBITX_WIFI_PASSWORD)")
	configDir := flag.String("config-dir", "", "Optional directory containing orbitx.config.sh / orbitx.local.config.sh")
	flag.Parse()

	cfg := loadOrbitxConfig(*configDir)
	targetSSID := firstNonEmpty(*ssid, os.Getenv("ORBITX_WIFI_SSID"), cfg["ORBITX_WIFI_SSID"])
	targetPass := firstNonEmpty(*wifiPass, os.Getenv("ORBITX_WIFI_PASSWORD"), cfg["ORBITX_WIFI_PASSWORD"])

	reader := bufio.NewReader(os.Stdin)
	if targetSSID == "" {
		var err error
		targetSSID, err = promptLine(reader, "Wi-Fi SSID: ")
		exitIfErr("reading SSID", err)
	}
	if targetSSID == "" {
		fatalf("ORBITX_WIFI_SSID is required")
	}
	if targetPass == "" && *wifiPass == "" && os.Getenv("ORBITX_WIFI_PASSWORD") == "" && cfg["ORBITX_WIFI_PASSWORD"] == "" {
		var err error
		targetPass, err = promptLine(reader, "Wi-Fi password (leave empty for open network): ")
		exitIfErr("reading Wi-Fi password", err)
	}

	rootPass := *sshPass
	if rootPass == "" {
		var err error
		rootPass, err = promptLine(reader, fmt.Sprintf("%s@%s password: ", *user, *host))
		exitIfErr("reading SSH password", err)
	}

	client, err := dialSSH(*host, *port, *user, rootPass)
	exitIfErr("connecting via SSH", err)
	defer client.Close()

	fmt.Printf("Uploading Wi-Fi helper to %s@%s:%d...\n", *user, *host, *port)
	exitIfErr("uploading wifi-on.sh", uploadScript(client, remoteWifiCli, headless.WifiOnScript))

	runID := randomHex(8)
	remoteLog := fmt.Sprintf("%s/orbitx-wifi-on-%s.log", remoteLogDir, runID)
	fmt.Printf("Switching wlan0 from hotspot to Wi-Fi client mode (SSID: %s)...\n", targetSSID)
	fmt.Println("Hotspot will turn off and this SSH session may disconnect immediately; that is expected.")

	if err := startWifiApply(client, targetSSID, targetPass, remoteLog); err != nil {
		if isDisconnectErr(err) {
			fmt.Printf("SSH disconnected during hotspot shutdown; Wi-Fi worker continues on the device (%s).\n", remoteLog)
			return
		}
		fatalf("starting Wi-Fi setup: %v", err)
	}

	fmt.Printf("Wi-Fi setup started in background on the device (log: %s).\n", remoteLog)
}

func dialSSH(host string, port int, user, password string) (*ssh.Client, error) {
	cfg := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{
			ssh.Password(password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					answers[i] = password
				}
				return answers, nil
			}),
		},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}
	return ssh.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)), cfg)
}

func shellSession(client *ssh.Client) (*ssh.Session, io.WriteCloser, *bytes.Buffer, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, nil, nil, err
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		sess.Close()
		return nil, nil, nil, err
	}
	var out bytes.Buffer
	sess.Stdout = &out
	sess.Stderr = &out
	if err := sess.Shell(); err != nil {
		sess.Close()
		return nil, nil, nil, fmt.Errorf("shell: %w", err)
	}
	return sess, stdin, &out, nil
}

func uploadScript(client *ssh.Client, remotePath string, content []byte) error {
	// The SSH server on this dongle (ssh/main.go) handles "exec" via
	// cmd.CombinedOutput() with no stdin and closes the channel after one
	// command.  The "shell" handler pipes channel↔stdin/stdout, so we use a
	// shell session and write commands over stdin instead.
	sess, stdin, out, err := shellSession(client)
	if err != nil {
		return err
	}
	defer sess.Close()

	// Normalize CRLF → LF for Android /system/bin/sh.
	normalized := bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	encoded := base64.StdEncoding.EncodeToString(normalized)
	tmp := remotePath + ".b64"

	// Write base64 blob in 60-char chunks (safe for all shell implementations).
	fmt.Fprintf(stdin, ": > %s\n", tmp)
	for i := 0; i < len(encoded); i += 60 {
		end := i + 60
		if end > len(encoded) {
			end = len(encoded)
		}
		fmt.Fprintf(stdin, "/system/bin/busybox printf '%%s' '%s' >> %s\n", encoded[i:end], tmp)
	}
	fmt.Fprintf(stdin, "/system/bin/busybox base64 -d '%s' > '%s' && rm -f '%s' && chmod 700 '%s' && echo UPLOAD_OK\n", tmp, remotePath, tmp, remotePath)
	fmt.Fprintf(stdin, "exit\n")
	stdin.Close()

	if err := sess.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	if !strings.Contains(out.String(), "UPLOAD_OK") {
		return fmt.Errorf("upload verification failed:\n%s", out.String())
	}
	return nil
}

func startWifiApply(client *ssh.Client, ssid, password, remoteLog string) error {
	sess, stdin, out, err := shellSession(client)
	if err != nil {
		return err
	}
	defer sess.Close()

	ssidB64 := base64.StdEncoding.EncodeToString([]byte(ssid))
	passB64 := base64.StdEncoding.EncodeToString([]byte(password))

	fmt.Fprintf(stdin,
		"umask 077 && "+
			"s=\"$(/system/bin/busybox printf '%%s' '%s' | /system/bin/busybox base64 -d)\" && "+
			"p=\"$(/system/bin/busybox printf '%%s' '%s' | /system/bin/busybox base64 -d)\" && "+
			"creds=/data/local/tmp/orbitx-wifi-credentials.$$ && "+
			"/system/bin/busybox printf '%%s\\n%%s\\n' \"$s\" \"$p\" > \"$creds\" && "+
			"chmod 600 \"$creds\" && : > %s && chown 0:2000 %s && chmod 640 %s && "+
			"/system/bin/busybox nohup sh %s --apply \"$creds\" %s </dev/null >>%s 2>&1 & echo APPLY_OK\n",
		ssidB64, passB64,
		remoteLog, remoteLog, remoteLog,
		remoteWifiCli, remoteLog, remoteLog,
	)
	fmt.Fprintf(stdin, "exit\n")
	stdin.Close()

	if err := sess.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	if !strings.Contains(out.String(), "APPLY_OK") {
		return fmt.Errorf("apply command failed:\n%s", out.String())
	}
	return nil
}

func loadOrbitxConfig(explicitDir string) map[string]string {
	cfg := make(map[string]string)
	var dirs []string
	if explicitDir != "" {
		dirs = append(dirs, explicitDir)
	}
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, wd, filepath.Join(wd, "wireguard-go"), filepath.Join(wd, "..", "wireguard-go"))
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		dirs = append(dirs, exeDir, filepath.Join(exeDir, "wireguard-go"))
	}

	seen := make(map[string]bool)
	for _, dir := range dirs {
		abs, err := filepath.Abs(dir)
		if err != nil || seen[abs] {
			continue
		}
		seen[abs] = true
		base := filepath.Join(abs, "orbitx.config.sh")
		local := filepath.Join(abs, "orbitx.local.config.sh")
		if fileExists(base) || fileExists(local) {
			parseConfigFile(base, cfg)
			parseConfigFile(local, cfg)
			break
		}
	}
	return cfg
}

func parseConfigFile(path string, cfg map[string]string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := envAssignRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key, val := m[1], strings.TrimSpace(m[2])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if dm := defaultValRe.FindStringSubmatch(val); dm != nil {
			val = dm[1]
		}
		cfg[key] = val
	}
}

func isDisconnectErr(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var exitMissing *ssh.ExitMissingError
	if errors.As(err, &exitMissing) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "eof") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "forcibly closed")
}

func promptLine(r *bufio.Reader, label string) (string, error) {
	fmt.Print(label)
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envIntOrDefault(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func exitIfErr(action string, err error) {
	if err != nil {
		fatalf("%s: %v", action, err)
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "wifi-connect: "+format+"\n", args...)
	os.Exit(1)
}
