package utils

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/peerendpoint"
	"golang.zx2c4.com/wireguard/z/models"
	"golang.zx2c4.com/wireguard/z/stun"

	"firebase.google.com/go/v4/db"
	"golang.org/x/crypto/curve25519"
)

type KeyUtils struct {
	isHost      bool
	privateKey  string
	publicKey   string
	stunClient  *stun.StunClient
	db          *db.Client
	databaseURL string
	uuid        string
	deviceName  string
	peer        *models.SignalingPeer
	current     *models.SignalingPeer
	mu          sync.Mutex
	conn        *net.UDPConn
	keysPath    string
	secret      string

	OnStartVPN            func(config string) error
	OnPeerEndpointChanged func(publicKey [32]byte) error
	OnStopVPN             func()
}

func (k *KeyUtils) SetPresharedSecret(secret string) {
	k.mu.Lock()
	k.secret = secret
	k.mu.Unlock()
}

type Keys struct {
	PrivateKey string `json:"privateKey"`
	PublicKey  string `json:"publicKey"`
}

func NewKeyUtils(db *db.Client, databaseURL string, isHost bool, deviceName string, uuid string, keysPath string) *KeyUtils {
	return &KeyUtils{
		db:          db,
		databaseURL: databaseURL,
		isHost:      isHost,
		deviceName:  deviceName,
		stunClient:  stun.NewStunClient(),
		uuid:        uuid,
		keysPath:    keysPath,
	}
}

func (k *KeyUtils) Init() error {
	if k.secret != "" {
		return k.deriveAndSaveKey()
	}
	return k.saveOrGetKey()
}

func (k *KeyUtils) deriveAndSaveKey() error {
	role := "slave"
	if k.isHost {
		role = "master"
	}
	seed := sha256.Sum256([]byte("orbitx/wireguard/private/" + k.uuid + "/" + role + "/" + k.secret))
	seed[0] &= 248
	seed[31] &= 127
	seed[31] |= 64

	var public [32]byte
	curve25519.ScalarBaseMult(&public, &seed)
	k.privateKey = base64.StdEncoding.EncodeToString(seed[:])
	k.publicKey = base64.StdEncoding.EncodeToString(public[:])

	filename := k.keysPath
	if filename == "" {
		filename = "orbitx_keys.json"
	}
	data, err := json.Marshal(Keys{PrivateKey: k.privateKey, PublicKey: k.publicKey})
	if err != nil {
		return err
	}
	return os.WriteFile(filename, data, 0600)
}

func (k *KeyUtils) generateKey() (string, string, error) {
	var priv [32]byte
	if _, err := rand.Read(priv[:]); err != nil {
		return "", "", err
	}

	var pub [32]byte
	curve25519.ScalarBaseMult(&pub, &priv)

	privB64 := base64.StdEncoding.EncodeToString(priv[:])
	pubB64 := base64.StdEncoding.EncodeToString(pub[:])

	return privB64, pubB64, nil
}

func (k *KeyUtils) saveOrGetKey() error {
	filename := k.keysPath
	if filename == "" {
		filename = "orbitx_keys.json"
	}
	data, err := os.ReadFile(filename)
	if err == nil {
		var keys Keys
		if err := json.Unmarshal(data, &keys); err == nil {
			k.privateKey = keys.PrivateKey
			k.publicKey = keys.PublicKey
			return nil
		}
	}

	priv, pub, err := k.generateKey()
	if err != nil {
		return err
	}
	k.privateKey = priv
	k.publicKey = pub

	keys := Keys{PrivateKey: priv, PublicKey: pub}
	data, _ = json.Marshal(keys)
	_ = os.WriteFile(filename, data, 0644)
	return nil
}

func (k *KeyUtils) StartVPNShared(ctx context.Context, sendStun func([]byte) error, registerOnStun func(func([]byte, *net.UDPAddr))) {
	registerOnStun(func(packet []byte, from *net.UDPAddr) {
		k.stunClient.ProcessPacket(packet)
	})

	if err := k.stunClient.StartShared(sendStun, func(addr net.IP, port int, changed bool) {
		if changed {
			nowMilli := time.Now().UnixMilli()
			k.mu.Lock()
			previousCurrent := k.current
			current := models.SignalingPeer{
				UID:                k.deviceName,
				PublicIP:           addr.String(),
				PublicPort:         port,
				WireguardPublicKey: k.publicKey,
				DeviceName:         k.deviceName,
				Online:             true,
				NetworkType:        "Go-Client",
				UpdatedAt:          nowMilli,
				LastSeen:           nowMilli,
				ProtocolVersion:    1,
			}
			k.current = &current
			peerData := current.ToMap()
			id := k.uuid
			k.mu.Unlock()

			fmt.Printf("[vpnengine] STUN endpoint changed to %s:%d\n", addr, port)
			if id == "" {
				fmt.Printf("[vpnengine] Cannot publish STUN endpoint: pairing ID is empty\n")
				return
			}

			// Match the Android Firebase role names.
			role := "slave"
			if k.isHost {
				role = "master"
			}

			// FIX: Changed path from "peers" to "pairings"
			path := fmt.Sprintf("pairings/%s/%s", id, role)
			fmt.Printf("[vpnengine] Publishing local endpoint to Firebase: %s\n", path)

			configApplied := k.Rerun(false)
			if configApplied && previousCurrent != nil && k.isHost {
				k.mu.Lock()
				peerKey := ""
				if k.peer != nil {
					peerKey = k.peer.WireguardPublicKey
				}
				onPeerEndpointChanged := k.OnPeerEndpointChanged
				k.mu.Unlock()
				if peerKey != "" && onPeerEndpointChanged != nil {
					peerKeyBytes, err := base64.StdEncoding.DecodeString(peerKey)
					if err != nil || len(peerKeyBytes) != 32 {
						fmt.Printf("[vpnengine] Cannot initiate handshake after local endpoint change: invalid peer public key\n")
					} else {
						var publicKey [32]byte
						copy(publicKey[:], peerKeyBytes)
						if err := onPeerEndpointChanged(publicKey); err != nil {
							fmt.Printf("[vpnengine] Failed to initiate handshake after local endpoint change: %v\n", err)
						}
					}
				}
			}

			go func() {
				writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				if err := k.db.NewRef(path).Update(writeCtx, peerData); err != nil {
					fmt.Printf("[vpnengine] Error publishing to Firebase: %v\n", err)
					return
				}
				fmt.Printf("[vpnengine] Published local endpoint to Firebase: %s:%d\n", addr, port)
			}()
		}
	}); err != nil {
		fmt.Printf("[vpnengine] Failed to start STUN endpoint discovery: %v\n", err)
	}
}

func (k *KeyUtils) Rerun(replacePeers bool) bool {
	k.mu.Lock()
	p := k.peer
	c := k.current
	privKey := k.privateKey
	muIsHost := k.isHost
	secret := k.secret
	k.mu.Unlock()

	if p == nil {
		fmt.Printf("[vpnengine] Cannot apply WireGuard config: peer data has not arrived from Firebase\n")
		return false
	}
	if c == nil {
		fmt.Printf("[vpnengine] Cannot apply WireGuard config: local STUN endpoint is not ready\n")
		return false
	}
	if privKey == "" {
		fmt.Printf("[vpnengine] Cannot apply WireGuard config: local private key is empty\n")
		return false
	}
	if p.PublicIP == "" || p.PublicPort <= 0 || p.WireguardPublicKey == "" {
		fmt.Printf("[vpnengine] Peer data incomplete: endpoint=%s:%d publicKeyPresent=%t\n", p.PublicIP, p.PublicPort, p.WireguardPublicKey != "")
		return false
	}

	// FIX: Use internal VPN IPs (10.0.0.x) instead of Public IPs for the Interface Address
	internalIP := "10.0.0.2"
	if muIsHost {
		internalIP = "10.0.0.1"
	}

	generator := &WireGuardConfigGenerator{}
	persistentKeepalive := 0
	if muIsHost {
		persistentKeepalive = 15
	}
	peerConfig := models.WireGuardPeer{
		EndpointIP:    p.PublicIP,
		EndpointPort:  p.PublicPort,
		PeerPublicKey: p.WireguardPublicKey,
		MyPrivateKey:  privKey,
		MyAddress:     fmt.Sprintf("%s/32", internalIP),
	}
	var config string
	if replacePeers {
		config = generator.GenerateWithPresharedKeyAndKeepalive(
			peerConfig, "1.1.1.1", "10.0.0.1/32,10.0.0.2/32", persistentKeepalive,
			derivePresharedKey(k.uuid, secret),
		)
	} else {
		config = generator.GeneratePeerUpdateWithPresharedKey(
			peerConfig, "1.1.1.1", "10.0.0.1/32,10.0.0.2/32", persistentKeepalive,
			derivePresharedKey(k.uuid, secret),
		)
	}
	if config == "" {
		fmt.Println("[vpnengine] Failed to generate WireGuard configuration: invalid key encoding")
		return false
	}

	if k.OnStartVPN == nil {
		fmt.Printf("[vpnengine] Cannot apply WireGuard config: Linux VPN callback is not registered\n")
		return false
	}
	if err := k.OnStartVPN(config); err != nil {
		fmt.Printf("[vpnengine] Failed to apply peer endpoint %s:%d: %v\n", p.PublicIP, p.PublicPort, err)
		return false
	}
	fmt.Printf("[vpnengine] Applied peer endpoint %s:%d\n", p.PublicIP, p.PublicPort)
	return true
}

func (k *KeyUtils) StartPeerListener(ctx context.Context) {
	role := "master"
	if k.isHost {
		role = "slave"
	}

	path := fmt.Sprintf("pairings/%s/%s", k.uuid, role)
	streamURL, err := url.Parse(strings.TrimRight(k.databaseURL, "/"))
	if err != nil || (streamURL.Scheme != "http" && streamURL.Scheme != "https") || streamURL.Host == "" {
		fmt.Printf("[vpnengine] Invalid Firebase database URL %q\n", k.databaseURL)
		return
	}
	streamURL.Path = strings.TrimRight(streamURL.Path, "/") + "/" + path + ".json"

	fmt.Printf("[vpnengine] Starting Firebase peer stream: %s\n", path)
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		fmt.Println("[vpnengine] Cannot start Firebase peer stream: default HTTP transport is not configurable")
		return
	}
	transport := defaultTransport.Clone()
	transport.ResponseHeaderTimeout = peerendpoint.FirebaseResponseHeaderTimeout
	client := &http.Client{Transport: transport}

	go func() {
		defer client.CloseIdleConnections()
		backoff := time.Second
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			startedAt := time.Now()
			err := k.consumePeerStream(ctx, client, streamURL.String(), path)
			if time.Since(startedAt) >= 30*time.Second {
				backoff = time.Second
			}
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				fmt.Printf("[vpnengine] Firebase peer stream disconnected: %v\n", err)
			}

			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return
			case <-timer.C:
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}()
}

func (k *KeyUtils) consumePeerStream(
	ctx context.Context,
	client *http.Client,
	streamURL, path string,
) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if readErr != nil {
			return fmt.Errorf("unexpected HTTP status %s (read response: %w)", resp.Status, readErr)
		}
		return fmt.Errorf("unexpected HTTP status %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	fmt.Printf("[vpnengine] Firebase peer stream connected at %s\n", path)
	current := make(map[string]interface{})
	return peerendpoint.ReadStreamWithIdleTimeout(
		ctx,
		resp.Body,
		peerendpoint.FirebaseStreamIdleTimeout,
		func(reader io.Reader) error {
			return readSSE(reader, func(eventType string, eventData []byte) error {
				switch eventType {
				case "keep-alive":
					return nil
				case "cancel", "auth_revoked":
					return fmt.Errorf("Firebase SSE %s: %s", eventType, strings.TrimSpace(string(eventData)))
				case "put", "patch":
					current, err = applyRTDBEvent(current, eventType, eventData)
					if err != nil {
						return fmt.Errorf("decode Firebase %s event: %w", eventType, err)
					}
					k.updatePeer(current, path)
					return nil
				default:
					return nil
				}
			})
		},
	)
}

func readSSE(reader io.Reader, handle func(eventType string, data []byte) error) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	eventType := ""
	var dataLines []string
	dispatch := func() error {
		if eventType == "" && len(dataLines) == 0 {
			return nil
		}
		if eventType == "" {
			eventType = "message"
		}
		err := handle(eventType, []byte(strings.Join(dataLines, "\n")))
		eventType = ""
		dataLines = dataLines[:0]
		return err
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, hasValue := strings.Cut(line, ":")
		if !hasValue {
			value = ""
		} else {
			value = strings.TrimPrefix(value, " ")
		}
		switch field {
		case "event":
			eventType = value
		case "data":
			dataLines = append(dataLines, value)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := dispatch(); err != nil {
		return err
	}
	return io.EOF
}

func applyRTDBEvent(current map[string]interface{}, eventType string, eventData []byte) (map[string]interface{}, error) {
	var event struct {
		Path string          `json:"path"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(eventData, &event); err != nil {
		return nil, err
	}
	var value interface{}
	if err := json.Unmarshal(event.Data, &value); err != nil {
		return nil, err
	}

	eventPath := strings.Trim(event.Path, "/")
	switch eventType {
	case "put":
		if eventPath == "" {
			if value == nil {
				return nil, nil
			}
			root, ok := value.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("expected object at root, got %T", value)
			}
			return root, nil
		}
		if current == nil {
			current = make(map[string]interface{})
		}
		setRTDBPath(current, eventPath, value)
	case "patch":
		patch, ok := value.(map[string]interface{})
		if !ok {
			return current, fmt.Errorf("expected object in patch, got %T", value)
		}
		if current == nil {
			current = make(map[string]interface{})
		}
		for key, patchValue := range patch {
			path := strings.Trim(strings.Join([]string{eventPath, key}, "/"), "/")
			setRTDBPath(current, path, patchValue)
		}
	default:
		return current, nil
	}
	return current, nil
}

func setRTDBPath(root map[string]interface{}, path string, value interface{}) {
	segments := strings.Split(path, "/")
	current := root
	for _, segment := range segments[:len(segments)-1] {
		child, ok := current[segment].(map[string]interface{})
		if !ok {
			child = make(map[string]interface{})
			current[segment] = child
		}
		current = child
	}
	last := segments[len(segments)-1]
	if value == nil {
		delete(current, last)
		return
	}
	current[last] = value
}

func (k *KeyUtils) updatePeer(data map[string]interface{}, path string) {
	if data == nil {
		k.mu.Lock()
		k.peer = nil
		k.mu.Unlock()
		fmt.Printf("[vpnengine] No peer data at %s\n", path)
		return
	}

	k.mu.Lock()
	var previous models.SignalingPeer
	if k.peer != nil {
		previous = *k.peer
	}
	k.peer = &models.SignalingPeer{
		UID:                getString(data, "uid"),
		PublicIP:           getString(data, "publicIp"),
		PublicPort:         getInt(data, "publicPort"),
		WireguardPublicKey: getString(data, "wireguardPublicKey"),
		DeviceName:         getString(data, "deviceName"),
		Online:             getBool(data, "online"),
		NetworkType:        getString(data, "networkType"),
	}
	peer := *k.peer
	isInitiator := k.isHost
	k.mu.Unlock()

	changed := previous.PublicIP == "" || peer.PublicIP != previous.PublicIP || peer.PublicPort != previous.PublicPort || peer.WireguardPublicKey != previous.WireguardPublicKey
	if changed {
		fmt.Printf("[vpnengine] Firebase peer changed: %s:%d -> %s:%d (public key changed=%t)\n",
			previous.PublicIP, previous.PublicPort, peer.PublicIP, peer.PublicPort,
			peer.WireguardPublicKey != previous.WireguardPublicKey)
		publicKeyChanged := previous.WireguardPublicKey != "" &&
			previous.WireguardPublicKey != peer.WireguardPublicKey
		if !k.Rerun(publicKeyChanged) || previous.PublicIP == "" ||
			publicKeyChanged || !isInitiator || k.OnPeerEndpointChanged == nil {
			return
		}
		publicKeyBytes, err := base64.StdEncoding.DecodeString(peer.WireguardPublicKey)
		if err != nil || len(publicKeyBytes) != 32 {
			fmt.Printf("[vpnengine] Cannot initiate handshake after peer update: invalid public key\n")
			return
		}
		var publicKey [32]byte
		copy(publicKey[:], publicKeyBytes)
		if err := k.OnPeerEndpointChanged(publicKey); err != nil {
			fmt.Printf("[vpnengine] Failed to initiate handshake after peer update: %v\n", err)
		}
	}
}

func (k *KeyUtils) GetStunClient() *stun.StunClient {
	return k.stunClient
}

func (k *KeyUtils) RefreshLocalEndpoint() {
	if err := k.stunClient.Refresh(); err != nil {
		fmt.Printf("[vpnengine] Failed to refresh STUN endpoint after handshake retry: %v\n", err)
	}
}

func (k *KeyUtils) RefreshAfterHandshakeRetry() {
	k.RefreshLocalEndpoint()
	k.RefreshPeerEndpoint()
}

func (k *KeyUtils) RefreshPeerEndpoint() {
	if k.db == nil {
		fmt.Println("[vpnengine] Failed to refresh Firebase peer after handshake retry: database client is unavailable")
		return
	}

	role := "master"
	if k.isHost {
		role = "slave"
	}
	path := fmt.Sprintf("pairings/%s/%s", k.uuid, role)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var peer map[string]interface{}
	if err := k.db.NewRef(path).Get(ctx, &peer); err != nil {
		fmt.Printf("[vpnengine] Failed to refresh Firebase peer after handshake retry: %v\n", err)
		return
	}
	k.updatePeer(peer, path)
}

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func getInt(m map[string]interface{}, key string) int {
	if v, ok := m[key].(float64); ok {
		return int(v)
	}
	if v, ok := m[key].(int); ok {
		return v
	}
	return 0
}

func getBool(m map[string]interface{}, key string) bool {
	if v, ok := m[key].(bool); ok {
		return v
	}
	return false
}
