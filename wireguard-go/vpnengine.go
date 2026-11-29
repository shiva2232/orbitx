package main

/*
#cgo LDFLAGS: -llog
#include <stdlib.h>
#include <jni.h>
#include <android/log.h>

static void OrbitXLog(int priority, const char* message) {
	__android_log_write(priority, "OrbitXGo", message);
}

static JavaVM* vpn_jvm = NULL;
static jclass home_vpn_service_class = NULL;

static const char* GetStringUTFCharsC(JNIEnv *env, jstring str) {
	if (str == NULL) return NULL;
	return (*env)->GetStringUTFChars(env, str, NULL);
}

static void ReleaseStringUTFCharsC(JNIEnv *env, jstring str, const char* chars) {
	if (str == NULL || chars == NULL) return;
	(*env)->ReleaseStringUTFChars(env, str, chars);
}

static void SaveJavaVMAndServiceClass(JNIEnv *env) {
	if (env == NULL) return;
	(*env)->GetJavaVM(env, &vpn_jvm);
	if (home_vpn_service_class != NULL) return;

	jclass local = (*env)->FindClass(env, "com/shiva2232/orbitx/HomeVpnService");
	if ((*env)->ExceptionCheck(env)) {
		(*env)->ExceptionClear(env);
		return;
	}
	if (local == NULL) return;

	home_vpn_service_class = (*env)->NewGlobalRef(env, local);
	(*env)->DeleteLocalRef(env, local);
}

static int ProtectSocketFdC(int fd) {
	if (vpn_jvm == NULL || home_vpn_service_class == NULL) return 0;
	JNIEnv *env = NULL;
	int shouldDetach = 0;
	jint envRes = (*vpn_jvm)->GetEnv(vpn_jvm, (void**)&env, JNI_VERSION_1_6);
	if (envRes == JNI_EDETACHED) {
		if ((*vpn_jvm)->AttachCurrentThread(vpn_jvm, &env, NULL) != JNI_OK) return 0;
		shouldDetach = 1;
	} else if (envRes != JNI_OK) {
		return 0;
	}

	jmethodID method = (*env)->GetStaticMethodID(env, home_vpn_service_class, "protectSocketFromNative", "(I)Z");
	if ((*env)->ExceptionCheck(env)) {
		(*env)->ExceptionClear(env);
		if (shouldDetach) (*vpn_jvm)->DetachCurrentThread(vpn_jvm);
		return 0;
	}
	if (method == NULL) {
		if (shouldDetach) (*vpn_jvm)->DetachCurrentThread(vpn_jvm);
		return 0;
	}

	jboolean protected = (*env)->CallStaticBooleanMethod(env, home_vpn_service_class, method, (jint)fd);
	if ((*env)->ExceptionCheck(env)) {
		(*env)->ExceptionClear(env);
		protected = JNI_FALSE;
	}

	if (shouldDetach) (*vpn_jvm)->DetachCurrentThread(vpn_jvm);
	return protected == JNI_TRUE ? 1 : 0;
}

static jstring NewStringUTFCharsC(JNIEnv *env, const char* value) {
	if (env == NULL || value == NULL) return NULL;
	return (*env)->NewStringUTF(env, value);
}
*/
import "C"

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/crypto/curve25519"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/peerendpoint"
	"golang.zx2c4.com/wireguard/tun"
)

var (
	mu       sync.Mutex
	engineMu sync.Mutex
	tunFd    int
	wgDevice *device.Device
	cancelFn context.CancelFunc
	status   = map[string]interface{}{
		"state": "DISCONNECTED",
		"stage": "stopped",
	}
	firebaseDB   = "https://orbitx-os-default-rtdb.asia-southeast1.firebasedatabase.app"
	stunBind     *conn.StdNetBind
	stunAddr     *net.UDPAddr
	stunServer   = "stun.l.google.com:19302"
	peerUpdateCh = make(chan struct{}, 1)
	forceStunCh  = make(chan struct{}, 1)

	privateKey   [32]byte
	publicKey    [32]byte
	presharedKey [32]byte
)

type androidLogWriter struct{}

func (androidLogWriter) Write(message []byte) (int, error) {
	line := strings.TrimRight(string(message), "\r\n")
	if line != "" {
		logToAndroid(C.ANDROID_LOG_INFO, line)
	}
	return len(message), nil
}

func logToAndroid(priority C.int, message string) {
	value := C.CString(message)
	defer C.free(unsafe.Pointer(value))
	C.OrbitXLog(priority, value)
}

func init() {
	log.SetFlags(0)
	log.SetOutput(androidLogWriter{})
	// Register socket protector to ensure Go network traffic bypasses the VPN tunnel
	conn.RegisterControlFn(func(network, address string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) {
			C.ProtectSocketFdC(C.int(fd))
		})
	})
}

//export SubmitTunFd
func SubmitTunFd(fd C.int) C.int {
	engineMu.Lock()
	defer engineMu.Unlock()

	mu.Lock()
	defer mu.Unlock()
	tunFd = int(fd)
	status["state"] = "TUN_READY"
	status["stage"] = "tun_ready"
	status["lastError"] = ""
	return 0
}

//export Java_com_shiva2232_orbitx_VpnBridge_submitTunFd
func Java_com_shiva2232_orbitx_VpnBridge_submitTunFd(env *C.JNIEnv, clazz C.jclass, fd C.jint) C.jint {
	C.SaveJavaVMAndServiceClass(env)
	return SubmitTunFd(fd)
}

//export Java_com_shiva2232_orbitx_VpnBridge_startEngine
func Java_com_shiva2232_orbitx_VpnBridge_startEngine(env *C.JNIEnv, clazz C.jclass, cpair C.jstring, crole C.jstring, csecret C.jstring) C.jint {
	C.SaveJavaVMAndServiceClass(env)
	p := C.GetStringUTFCharsC(env, cpair)
	r := C.GetStringUTFCharsC(env, crole)
	s := C.GetStringUTFCharsC(env, csecret)

	pair := C.GoString(p)
	role := C.GoString(r)
	secret := C.GoString(s)

	C.ReleaseStringUTFCharsC(env, cpair, p)
	C.ReleaseStringUTFCharsC(env, crole, r)
	C.ReleaseStringUTFCharsC(env, csecret, s)

	return StartEngine(C.CString(pair), C.CString(role), C.CString(secret))
}

//export Java_com_shiva2232_orbitx_VpnBridge_stopEngine
func Java_com_shiva2232_orbitx_VpnBridge_stopEngine(env *C.JNIEnv, clazz C.jclass) C.jint {
	return StopEngine()
}

//export Java_com_shiva2232_orbitx_VpnBridge_getStatusJSON
func Java_com_shiva2232_orbitx_VpnBridge_getStatusJSON(env *C.JNIEnv, clazz C.jclass) C.jstring {
	value := C.CString(statusJSON())
	defer C.free(unsafe.Pointer(value))
	return C.NewStringUTFCharsC(env, value)
}

//export StartEngine
func StartEngine(cpair *C.char, crole *C.char, csecret *C.char) C.int {
	engineMu.Lock()
	defer engineMu.Unlock()

	pair := C.GoString(cpair)
	role := C.GoString(crole)
	secret := C.GoString(csecret)
	C.free(unsafe.Pointer(cpair))
	C.free(unsafe.Pointer(crole))
	if csecret != nil {
		C.free(unsafe.Pointer(csecret))
	}
	if pair == "" || secret == "" {
		recordError("configuration", fmt.Errorf("pairing hash and pre-shared secret are required"), "")
		return -1
	}
	deriveIdentity(pair, role, secret)
	localPublicKey := base64.StdEncoding.EncodeToString(publicKey[:])

	mu.Lock()
	if tunFd <= 0 {
		mu.Unlock()
		recordError("tun", fmt.Errorf("VPN service did not provide a TUN descriptor"), "")
		return -2
	}
	if cancelFn != nil {
		cancelFn()
	}
	var ctx context.Context
	ctx, cancelFn = context.WithCancel(context.Background())
	mu.Unlock()

	// Android's VpnService has already created and configured this TUN file
	// descriptor. CreateTUNFromFile starts a NETLINK_ROUTE monitor, which an
	// unprivileged Android app is not allowed to bind, preventing the engine
	// from ever reaching its Firebase bootstrap publish.
	tunDev, _, err := tun.CreateUnmonitoredTUNFromFD(tunFd)
	if err != nil {
		recordError("create_tun", err, "")
		return -3
	}

	bind := conn.NewDefaultBind()
	stdBind, ok := bind.(*conn.StdNetBind)
	if !ok {
		tunDev.Close()
		recordError("udp_bind", fmt.Errorf("default bind is not a UDP bind"), "")
		return -4
	}
	logger := &device.Logger{
		Verbosef: func(format string, args ...any) {
			logToAndroid(C.ANDROID_LOG_DEBUG, fmt.Sprintf("WireGuard: "+format, args...))
		},
		Errorf: func(format string, args ...any) {
			logToAndroid(C.ANDROID_LOG_ERROR, fmt.Sprintf("WireGuard: "+format, args...))
		},
	}
	wgDev := device.NewDevice(tunDev, bind, logger)
	wgDev.HandshakeInitiationAllowed = func() bool {
		return normalizeRole(role) == "master"
	}
	wgDev.OnHandshakeRetry = func() {
		select {
		case forceStunCh <- struct{}{}:
		default:
		}
	}
	var restartOnce sync.Once
	wgDev.UnknownPacketHandler = func(_ conn.Endpoint) {
		restartOnce.Do(func() {
			log.Printf("[vpnengine] Unknown UDP packet detected; requesting Android VPN restart")
			updateStatus(map[string]interface{}{"restartRequested": true})
		})
	}

	mu.Lock()
	wgDevice = wgDev
	stunBind = stdBind
	status["state"] = "CONNECTING"
	status["stage"] = "starting_wireguard"
	status["lastError"] = ""
	status["restartRequested"] = false
	status["peerEndpointReady"] = false
	status["peerFeedConnected"] = false
	status["localEndpointState"] = "waiting"
	status["stunState"] = "resolving"
	delete(status, "peerIp")
	delete(status, "peerPort")
	delete(status, "peerPublicKey")
	delete(status, "publicIp")
	delete(status, "publicPort")
	mu.Unlock()

	log.Printf("[vpnengine] TUN attached; initializing WireGuard")
	if err := wgDev.IpcSet("listen_port=0\n"); err != nil {
		recordError("wireguard_configure", err, "")
		wgDev.Close()
		return -5
	}
	if err := wgDev.Up(); err != nil {
		recordError("wireguard_start", err, "")
		wgDev.Close()
		return -6
	}
	updateStatus(map[string]interface{}{"stage": "discovering_endpoint", "lastError": ""})
	log.Printf("[vpnengine] WireGuard is up; discovering public endpoint and waiting for peer")

	stdBind.OnStunPacket = func(packet []byte, _ *net.UDPAddr) {
		if ip, port, err := parseStunResponse(packet); err == nil {
			updateLocalEndpoint(ctx, pair, role, ip, port, localPublicKey)
		} else {
			log.Printf("[vpnengine] Could not parse STUN response: %v", err)
		}
	}
	if addr, err := net.ResolveUDPAddr("udp", stunServer); err == nil {
		stunAddr = addr
		updateStatus(map[string]interface{}{"stunState": "ready"})
	} else {
		updateStatus(map[string]interface{}{"stunState": "resolve_failed"})
		recordError("stun_resolve", err, "")
	}

	go heartbeatLoop(ctx, pair, role)
	go listenPeerEndpoint(ctx, pair, oppositeRole(role))
	go monitorHandshake(ctx, wgDev)

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-peerUpdateCh:
				mu.Lock()
				pip, _ := status["peerIp"].(string)
				pport, _ := status["peerPort"].(int)
				pubKeyB64, _ := status["peerPublicKey"].(string)
				mu.Unlock()

				if pip != "" && pport > 0 && pubKeyB64 != "" {
					applyWireGuardConfig(wgDev, pip, pport, pubKeyB64, normalizeRole(role) == "master")
				}
			}
		}
	}()

	return 0
}

func applyWireGuardConfig(dev *device.Device, ip string, port int, pubKeyB64 string, initiator bool) {
	pubKeyBytes, err := base64.StdEncoding.DecodeString(pubKeyB64)
	if err != nil || len(pubKeyBytes) != 32 {
		recordError("peer_key", fmt.Errorf("peer public key is not valid base64"), "")
		return
	}

	pubKeyHex := hex.EncodeToString(pubKeyBytes)
	privKeyHex := hex.EncodeToString(privateKey[:])
	pskHex := hex.EncodeToString(derivePresharedKey())
	var publicKey device.NoisePublicKey
	copy(publicKey[:], pubKeyBytes)
	peerAlreadyConfigured := dev.LookupPeer(publicKey) != nil
	replacePeers := ""
	if !peerAlreadyConfigured {
		replacePeers = "replace_peers=true\n"
	}
	persistentKeepalive := 0
	if initiator {
		persistentKeepalive = 15
	}

	uapi := fmt.Sprintf("private_key=%s\n%spublic_key=%s\npreshared_key=%s\nendpoint=%s:%d\nreplace_allowed_ips=true\nallowed_ip=10.0.0.1/32\nallowed_ip=10.0.0.2/32\npersistent_keepalive_interval=%d\n",
		privKeyHex, replacePeers, pubKeyHex, pskHex, ip, port, persistentKeepalive)

	if err := dev.IpcSet(uapi); err != nil {
		recordError("peer_configure", err, "")
	} else {
		peer := dev.LookupPeer(publicKey)
		if peer == nil {
			recordError("peer_configure", fmt.Errorf("configured peer is unavailable"), "")
			return
		}
		if initiator {
			var err error
			if peerAlreadyConfigured {
				err = peer.SendHandshakeInitiationNow()
			} else {
				err = peer.SendHandshakeInitiation(false)
			}
			if err != nil {
				recordError("peer_handshake", err, "")
				return
			}
		}
		updateStatus(map[string]interface{}{
			"state":             "CONNECTING",
			"stage":             "waiting_for_handshake",
			"peerEndpointReady": true,
			"peerIp":            ip,
			"peerPort":          port,
			"lastError":         "",
		})
		if initiator {
			log.Printf("[vpnengine] Applied peer configuration: %s:%d; handshake initiation requested", ip, port)
		} else {
			log.Printf("[vpnengine] Applied peer configuration: %s:%d; waiting for master to initiate", ip, port)
		}
	}
}

func monitorHandshake(ctx context.Context, dev *device.Device) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	wasConnected := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		uapi, err := dev.IpcGet()
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("[vpnengine] Failed to read WireGuard handshake status: %v", err)
			}
			continue
		}

		lastHandshake := parseLastHandshake(uapi)
		state := "CONNECTING"
		lastHandshakeMs := int64(0)
		if !lastHandshake.IsZero() {
			age := time.Since(lastHandshake)
			lastHandshakeMs = lastHandshake.UnixMilli()
			if age >= 0 && age < device.RejectAfterTime {
				state = "CONNECTED"
			}
		}
		mu.Lock()
		peerEndpointReady, _ := status["peerEndpointReady"].(bool)
		mu.Unlock()
		stage := "waiting_for_peer"
		if peerEndpointReady {
			stage = "waiting_for_handshake"
		}
		if state == "CONNECTED" {
			stage = "connected"
			if !wasConnected {
				log.Printf("[vpnengine] WireGuard peer handshake established")
			}
		} else if wasConnected {
			log.Printf("[vpnengine] WireGuard peer handshake expired; waiting for peer")
		}
		wasConnected = state == "CONNECTED"
		updateStatus(map[string]interface{}{
			"state":           state,
			"stage":           stage,
			"lastHandshakeMs": lastHandshakeMs,
		})
	}
}

func parseLastHandshake(uapi string) time.Time {
	var seconds, nanoseconds int64
	for _, line := range strings.Split(uapi, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "last_handshake_time_sec":
			seconds, _ = strconv.ParseInt(value, 10, 64)
		case "last_handshake_time_nsec":
			nanoseconds, _ = strconv.ParseInt(value, 10, 64)
			if seconds > 0 {
				return time.Unix(seconds, nanoseconds)
			}
		}
	}
	return time.Time{}
}

func writeEndpointToFirebase(ctx context.Context, hash, role, ip string, port int, peerPublicKey string) {
	url := fmt.Sprintf("%s/pairings/%s/%s.json", firebaseDB, hash, normalizeRole(role))
	payload := map[string]interface{}{
		"publicIp":           ip,
		"publicPort":         port,
		"wireguardPublicKey": peerPublicKey,
		"updatedAt":          time.Now().UnixMilli(),
		"online":             true,
	}
	b, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(b))
	if err != nil {
		recordError("endpoint_publish", err, hash)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := protectedHTTPClient(10 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		recordError("endpoint_publish", err, hash)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		recordError("endpoint_publish", fmt.Errorf("Firebase returned HTTP %s", resp.Status), hash)
		return
	}
	updateStatus(map[string]interface{}{"localEndpointState": "published", "lastError": ""})
	log.Printf("[vpnengine] Firebase Updated for %s: %s:%d", role, ip, port)
}

func listenPeerEndpoint(ctx context.Context, hash, peerRole string) {
	url := fmt.Sprintf("%s/pairings/%s/%s.json", firebaseDB, hash, normalizeRole(peerRole))
	lastFailureLog := time.Time{}
	reportFailure := func(err error) {
		message := safeErrorMessage(err, hash)
		updateStatus(map[string]interface{}{
			"peerFeedConnected": false,
			"lastError":         message,
			"lastErrorStage":    "peer_directory",
		})
		if time.Since(lastFailureLog) >= 15*time.Second {
			log.Printf("[vpnengine] Peer directory unavailable: %s", message)
			lastFailureLog = time.Now()
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			reportFailure(err)
			time.Sleep(2 * time.Second)
			continue
		}
		req.Header.Set("Accept", "text/event-stream")
		client := protectedHTTPClient(0)
		resp, err := client.Do(req)
		if err != nil {
			reportFailure(err)
			time.Sleep(2 * time.Second)
			continue
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			reportFailure(fmt.Errorf("Firebase returned HTTP %s", resp.Status))
			resp.Body.Close()
			time.Sleep(2 * time.Second)
			continue
		}
		lastFailureLog = time.Time{}
		updateStatus(map[string]interface{}{
			"peerFeedConnected": true,
			"stage":             "waiting_for_peer",
			"lastError":         "",
		})
		log.Printf("[vpnengine] Peer directory stream connected; waiting for %s endpoint", peerRole)

		streamErr := peerendpoint.ReadStreamWithIdleTimeout(
			ctx,
			resp.Body,
			peerendpoint.FirebaseStreamIdleTimeout,
			func(stream io.Reader) error {
				reader := bufio.NewReader(stream)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return err
					}
					line = strings.TrimSpace(line)
					if strings.HasPrefix(line, "data: ") {
						data := strings.TrimPrefix(line, "data: ")
						if data == "null" || data == "{}" {
							continue
						}
						mu.Lock()
						oldIP, _ := status["peerIp"].(string)
						oldPort, _ := status["peerPort"].(int)
						oldKey, _ := status["peerPublicKey"].(string)
						previous := peerendpoint.Endpoint{
							PublicIP:   oldIP,
							PublicPort: oldPort,
							PublicKey:  oldKey,
						}
						mu.Unlock()
						endpoint, ok, err := peerendpoint.ApplyFirebaseEvent([]byte(data), previous)
						if err != nil {
							log.Printf("[vpnengine] Ignoring malformed peer directory event: %v", err)
							continue
						}
						if !ok {
							continue
						}

						mu.Lock()
						status["peerIp"] = endpoint.PublicIP
						status["peerPort"] = endpoint.PublicPort
						status["peerPublicKey"] = endpoint.PublicKey
						status["peerEndpointReady"] = true
						status["stage"] = "peer_endpoint_received"
						status["lastError"] = ""
						mu.Unlock()
						if endpoint.ChangedFrom(previous) {
							log.Printf("[vpnengine] Firebase peer changed: %s:%d -> %s:%d (public key changed=%t)",
								previous.PublicIP, previous.PublicPort,
								endpoint.PublicIP, endpoint.PublicPort,
								previous.PublicKey != endpoint.PublicKey)
							select {
							case peerUpdateCh <- struct{}{}:
							default:
							}
						}
					}
				}
			},
		)
		if streamErr != nil && ctx.Err() == nil {
			reportFailure(fmt.Errorf("peer directory stream ended: %w", streamErr))
		}
		resp.Body.Close()
		time.Sleep(2 * time.Second)
	}
}

func heartbeatLoop(ctx context.Context, hash, role string) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		requestStunBinding()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-forceStunCh:
		}
	}
}

func requestStunBinding() {
	mu.Lock()
	bind, addr := stunBind, stunAddr
	mu.Unlock()
	if bind == nil {
		return
	}
	if addr == nil {
		updateStatus(map[string]interface{}{"stunState": "server_unavailable"})
		return
	}
	req := make([]byte, 20)
	binary.BigEndian.PutUint16(req[0:2], 0x0001)
	binary.BigEndian.PutUint32(req[4:8], 0x2112A442)
	txid := make([]byte, 12)
	if _, err := rand.Read(txid); err != nil {
		recordError("stun_random", err, "")
		return
	}
	copy(req[8:20], txid)
	if err := bind.SendStunPacket(req, addr); err != nil {
		updateStatus(map[string]interface{}{"stunState": "send_failed"})
		recordError("stun_send", err, "")
		return
	}
	updateStatus(map[string]interface{}{"stunState": "request_sent"})
}

func parseStunResponse(resp []byte) (string, int, error) {
	n := len(resp)
	if n < 20 {
		return "", 0, fmt.Errorf("short STUN response")
	}
	pos := 20
	for pos+4 <= n {
		atype := binary.BigEndian.Uint16(resp[pos : pos+2])
		alen := int(binary.BigEndian.Uint16(resp[pos+2 : pos+4]))
		pos += 4
		if atype == 0x0020 && alen >= 8 {
			xport := binary.BigEndian.Uint16(resp[pos+2 : pos+4])
			port := int(xport ^ (0x2112))
			xaddr := binary.BigEndian.Uint32(resp[pos+4 : pos+8])
			ipInt := xaddr ^ 0x2112A442
			ip := net.IPv4(byte(ipInt>>24), byte(ipInt>>16), byte(ipInt>>8), byte(ipInt)).String()
			return ip, port, nil
		}
		pos += (alen + 3) &^ 3
	}
	return "", 0, fmt.Errorf("no XOR-MAPPED-ADDRESS")
}

func updateLocalEndpoint(ctx context.Context, hash, role, ip string, port int, peerPublicKey string) {
	mu.Lock()
	previousIP, _ := status["publicIp"].(string)
	previousPort, _ := status["publicPort"].(int)
	status["publicIp"], status["publicPort"] = ip, port
	status["stunState"] = "mapped"
	mu.Unlock()
	if previousIP != ip || previousPort != port {
		log.Printf("[vpnengine] STUN mapped public endpoint %s:%d", ip, port)
		updateStatus(map[string]interface{}{"localEndpointState": "publishing"})
		if previousIP != "" && normalizeRole(role) == "master" {
			mu.Lock()
			dev := wgDevice
			peerPublicKey, _ := status["peerPublicKey"].(string)
			mu.Unlock()
			if dev != nil && peerPublicKey != "" {
				peerKeyBytes, err := base64.StdEncoding.DecodeString(peerPublicKey)
				if err != nil || len(peerKeyBytes) != 32 {
					recordError("peer_key", fmt.Errorf("peer public key is not valid base64"), "")
				} else {
					var peerKey device.NoisePublicKey
					copy(peerKey[:], peerKeyBytes)
					if peer := dev.LookupPeer(peerKey); peer != nil {
						if err := peer.SendHandshakeInitiationNow(); err != nil {
							recordError("peer_handshake", err, "")
						}
					}
				}
			}
		}
		go func() {
			writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			writeEndpointToFirebase(writeCtx, hash, role, ip, port, peerPublicKey)
		}()
	}
}

func deriveIdentity(pair, role, secret string) {
	seed := sha256.Sum256([]byte("orbitx/wireguard/private/" + pair + "/" + normalizeRole(role) + "/" + secret))
	copy(privateKey[:], seed[:])
	privateKey[0] &= 248
	privateKey[31] &= 127
	privateKey[31] |= 64
	curve25519.ScalarBaseMult(&publicKey, &privateKey)
	presharedKey = sha256.Sum256([]byte("orbitx/wireguard/psk/" + pair + "/" + secret))
}

func derivePresharedKey() []byte {
	return presharedKey[:]
}

func protectedHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(network, address string, conn syscall.RawConn) error {
			return conn.Control(func(fd uintptr) { C.ProtectSocketFdC(C.int(fd)) })
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			ResponseHeaderTimeout: peerendpoint.FirebaseResponseHeaderTimeout,
		},
	}
}

func normalizeRole(role string) string {
	r := strings.ToLower(role)
	if r == "host" || r == "master" {
		return "master"
	}
	return "slave"
}

func oppositeRole(role string) string {
	if normalizeRole(role) == "master" {
		return "slave"
	}
	return "master"
}

func updateStatus(m map[string]interface{}) {
	mu.Lock()
	defer mu.Unlock()
	for k, v := range m {
		status[k] = v
	}
}

func safeErrorMessage(err error, redactedValue string) string {
	message := err.Error()
	if redactedValue != "" {
		message = strings.ReplaceAll(message, redactedValue, "[redacted]")
	}
	return message
}

func recordError(stage string, err error, pairingHash string) {
	message := safeErrorMessage(err, pairingHash)
	updateStatus(map[string]interface{}{"lastError": message, "lastErrorStage": stage})
	log.Printf("[vpnengine] %s: %s", stage, message)
}

func statusJSON() string {
	mu.Lock()
	defer mu.Unlock()
	value, err := json.Marshal(status)
	if err != nil {
		return `{"state":"UNKNOWN"}`
	}
	return string(value)
}

//export GetStatusJSON
func GetStatusJSON() *C.char {
	return C.CString(statusJSON())
}

//export FreeCString
func FreeCString(value *C.char) {
	if value != nil {
		C.free(unsafe.Pointer(value))
	}
}

//export StopEngine
func StopEngine() C.int {
	engineMu.Lock()
	defer engineMu.Unlock()

	mu.Lock()
	cancel := cancelFn
	dev := wgDevice
	cancelFn = nil
	wgDevice = nil
	tunFd = 0
	stunBind = nil
	stunAddr = nil
	if cancel != nil {
		cancel()
	}
	mu.Unlock()

	if dev != nil {
		dev.Close()
	}

	mu.Lock()
	status = map[string]interface{}{"state": "DISCONNECTED", "stage": "stopped"}
	mu.Unlock()
	return 0
}

//export Java_com_shiva2232_orbitx_VpnBridge_notifyNetworkChanged
func Java_com_shiva2232_orbitx_VpnBridge_notifyNetworkChanged(env *C.JNIEnv, clazz C.jclass) C.jint {
	select {
	case forceStunCh <- struct{}{}:
	default:
	}
	return 0
}

func main() {}
