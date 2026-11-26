package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRoomHubAutomaticallyPairsFirstWaitingOppositeRole(t *testing.T) {
	hub, err := newRoomHub(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatalf("create room hub: %v", err)
	}
	a, aDER := newTestPeer(t, "A")
	b, bDER := newTestPeer(t, "B")

	if err := hub.connect(a, aDER); err != nil {
		t.Fatalf("connect A: %v", err)
	}
	if err := hub.connect(b, bDER); err != nil {
		t.Fatalf("connect B: %v", err)
	}
	if a.pairID == "" || a.pairID != b.pairID {
		t.Fatalf("pair IDs = %q and %q, want same non-empty ID", a.pairID, b.pairID)
	}
	if hub.devices[a.uid].PartnerUID != b.uid || hub.devices[b.uid].PartnerUID != a.uid {
		t.Fatal("automatic pairing was not persisted in both device records")
	}
	if hub.rooms[a.pairID].peers["A"] != a || hub.rooms[a.pairID].peers["B"] != b {
		t.Fatal("paired room does not contain both peers")
	}
	if got := readEnvelope(t, a.send).Type; got != "pair-waiting" {
		t.Fatalf("A first message = %q, want pair-waiting", got)
	}
}

func TestRoomHubUsesFIFOForNewPairsAndKeepsPairsSeparate(t *testing.T) {
	hub, err := newRoomHub(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatalf("create room hub: %v", err)
	}
	a1, a1DER := newTestPeer(t, "A")
	a2, a2DER := newTestPeer(t, "A")
	b1, b1DER := newTestPeer(t, "B")
	b2, b2DER := newTestPeer(t, "B")

	for _, entry := range []struct {
		peer *peer
		der  []byte
	}{{a1, a1DER}, {a2, a2DER}, {b1, b1DER}, {b2, b2DER}} {
		if err := hub.connect(entry.peer, entry.der); err != nil {
			t.Fatalf("connect %s: %v", entry.peer.role, err)
		}
	}
	if a1.pairID != b1.pairID || a2.pairID != b2.pairID {
		t.Fatal("new devices were not paired in FIFO order")
	}
	if a1.pairID == a2.pairID {
		t.Fatal("separate pairs share the same room ID")
	}
}

func TestRoomHubRelaysBinaryMediaOnlyDuringAnActiveCall(t *testing.T) {
	hub, err := newRoomHub(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatalf("create room hub: %v", err)
	}
	a, aDER := newTestPeer(t, "A")
	b, bDER := newTestPeer(t, "B")
	if err := hub.connect(a, aDER); err != nil {
		t.Fatalf("connect A: %v", err)
	}
	if err := hub.connect(b, bDER); err != nil {
		t.Fatalf("connect B: %v", err)
	}
	for len(a.send) > 0 {
		<-a.send
	}
	for len(b.send) > 0 {
		<-b.send
	}

	frame := make([]byte, mediaFrameHeaderSize+3)
	frame[0] = 1
	frame[1] = 1
	copy(frame[mediaFrameHeaderSize:], []byte{1, 2, 3})
	hub.relayMedia(a, frame)
	if len(b.send) != 0 {
		t.Fatal("media was relayed before the call was accepted")
	}

	hub.relay(a, envelope{Type: "call-request"})
	if got := readEnvelope(t, b.send).Type; got != "call-request" {
		t.Fatalf("call message = %q, want call-request", got)
	}
	hub.relayMedia(a, frame)
	select {
	case got := <-b.send:
		if got.messageType != websocket.BinaryMessage {
			t.Fatalf("media message type = %d, want binary", got.messageType)
		}
		if string(got.data) != string(frame) {
			t.Fatal("relayed media frame payload changed")
		}
	default:
		t.Fatal("media frame was not relayed during the call")
	}

	hub.relay(a, envelope{Type: "call-end"})
	if got := readEnvelope(t, b.send).Type; got != "call-end" {
		t.Fatalf("call-end message = %q, want call-end", got)
	}
	hub.relayMedia(a, frame)
	if len(b.send) != 0 {
		t.Fatal("media was relayed after the call ended")
	}
}

func TestRoomHubDoesNotPruneActiveRoomsAfterLongCalls(t *testing.T) {
	hub, err := newRoomHub(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatalf("create room hub: %v", err)
	}
	a, aDER := newTestPeer(t, "A")
	b, bDER := newTestPeer(t, "B")
	if err := hub.connect(a, aDER); err != nil {
		t.Fatalf("connect A: %v", err)
	}
	if err := hub.connect(b, bDER); err != nil {
		t.Fatalf("connect B: %v", err)
	}
	room := hub.rooms[a.pairID]
	room.callActive = true
	room.lastActivity = time.Now().Add(-30 * time.Hour)

	hub.pruneInactiveRooms(time.Now().Add(-roomLifetime))
	if hub.rooms[a.pairID] != room {
		t.Fatal("active room was pruned while both peers remained connected")
	}
	if !room.callActive {
		t.Fatal("active call state was lost during pruning")
	}
}

func TestValidMediaFrameRejectsMalformedFrames(t *testing.T) {
	validVideo := make([]byte, mediaFrameHeaderSize)
	validVideo[0] = 1
	validAudio := make([]byte, mediaFrameHeaderSize)
	validAudio[0] = 2
	invalidFlags := append([]byte(nil), validVideo...)
	invalidFlags[1] = 2
	invalidType := append([]byte(nil), validVideo...)
	invalidType[0] = 3
	invalidAudioFlags := append([]byte(nil), validAudio...)
	invalidAudioFlags[1] = 1
	oversized := make([]byte, maxMediaFrameSize+1)

	for name, frame := range map[string][]byte{
		"video":               validVideo,
		"audio":               validAudio,
		"empty":               nil,
		"short":               make([]byte, mediaFrameHeaderSize-1),
		"unknown type":        invalidType,
		"unknown video flags": invalidFlags,
		"audio with key flag": invalidAudioFlags,
		"oversized":           oversized,
	} {
		if got, want := validMediaFrame(frame), name == "video" || name == "audio"; got != want {
			t.Errorf("validMediaFrame(%s) = %t, want %t", name, got, want)
		}
	}
}

func TestPinnedDevicesReconnectToTheirStoredPartner(t *testing.T) {
	registry := filepath.Join(t.TempDir(), "peers.json")
	hub, err := newRoomHub(registry)
	if err != nil {
		t.Fatalf("create room hub: %v", err)
	}
	a, aDER := newTestPeer(t, "A")
	b, bDER := newTestPeer(t, "B")
	if err := hub.connect(a, aDER); err != nil {
		t.Fatalf("connect A: %v", err)
	}
	if err := hub.connect(b, bDER); err != nil {
		t.Fatalf("connect B: %v", err)
	}
	pairID := a.pairID

	restartedHub, err := newRoomHub(registry)
	if err != nil {
		t.Fatalf("reload room hub: %v", err)
	}
	reconnectedA, _ := newTestPeerWithKey(t, "B", aDER)
	reconnectedB, _ := newTestPeerWithKey(t, "A", bDER)
	if err := restartedHub.connect(reconnectedA, aDER); err != nil {
		t.Fatalf("reconnect A using selected B role: %v", err)
	}
	if err := restartedHub.connect(reconnectedB, bDER); err != nil {
		t.Fatalf("reconnect B using selected A role: %v", err)
	}
	if reconnectedA.pairID != pairID || reconnectedB.pairID != pairID {
		t.Fatal("reconnected devices did not return to their stored pair")
	}
	if restartedHub.rooms[pairID].peers["A"] != reconnectedB || restartedHub.rooms[pairID].peers["B"] != reconnectedA {
		t.Fatal("reconnected devices were not assigned their selected roles")
	}
}

func TestVerifyDeviceSignature(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	nonce := []byte("random server challenge")
	digest := sha256.Sum256(nonce)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatalf("sign challenge: %v", err)
	}
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	if !verifyDeviceSignature(&key.PublicKey, nonce, signature) {
		t.Fatal("valid signature was rejected")
	}
	signature[0] ^= 0xff
	if verifyDeviceSignature(&key.PublicKey, nonce, signature) {
		t.Fatal("modified signature was accepted")
	}
}

func TestWebSocketChallengeAuthenticatesAndAutomaticallyPairsDevices(t *testing.T) {
	application, err := newApp(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	server := httptest.NewTLSServer(application.routes())
	defer server.Close()

	aKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate A key: %v", err)
	}
	bKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate B key: %v", err)
	}
	a, err := dialAuthenticatedPeer(t, server.URL, "A", aKey)
	if err != nil {
		t.Fatalf("authenticate A: %v", err)
	}
	defer a.Close()
	if got := readWebSocketEnvelope(t, a).Type; got != "pair-waiting" {
		t.Fatalf("first A message = %q, want pair-waiting", got)
	}

	b, err := dialAuthenticatedPeer(t, server.URL, "B", bKey)
	if err != nil {
		t.Fatalf("authenticate B: %v", err)
	}
	defer b.Close()
	if got := readWebSocketEnvelope(t, b).Type; got != "pair-waiting" {
		t.Fatalf("first B message = %q, want pair-waiting", got)
	}
	if got := readWebSocketEnvelope(t, b).Type; got != "pair-ready" {
		t.Fatalf("second B message = %q, want pair-ready", got)
	}
	if got := readWebSocketEnvelope(t, b).Type; got != "room-ready" {
		t.Fatalf("third B message = %q, want room-ready", got)
	}
	if got := readWebSocketEnvelope(t, b).Type; got != "peer-status" {
		t.Fatalf("fourth B message = %q, want peer-status", got)
	}
	if got := readWebSocketEnvelope(t, a).Type; got != "pair-ready" {
		t.Fatalf("second A message = %q, want pair-ready", got)
	}
}

func TestWebSocketRelaysBinaryMediaAfterCallRequest(t *testing.T) {
	application, err := newApp(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	server := httptest.NewTLSServer(application.routes())
	defer server.Close()

	aKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate A key: %v", err)
	}
	bKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate B key: %v", err)
	}
	a, err := dialAuthenticatedPeer(t, server.URL, "A", aKey)
	if err != nil {
		t.Fatalf("authenticate A: %v", err)
	}
	defer a.Close()
	b, err := dialAuthenticatedPeer(t, server.URL, "B", bKey)
	if err != nil {
		t.Fatalf("authenticate B: %v", err)
	}
	defer b.Close()

	for _, conn := range []*websocket.Conn{a, b} {
		for {
			message := readWebSocketEnvelope(t, conn)
			if message.Type == "peer-status" {
				break
			}
		}
	}

	if err := a.WriteJSON(envelope{Type: "call-request"}); err != nil {
		t.Fatalf("send call request: %v", err)
	}
	if got := readWebSocketEnvelope(t, b).Type; got != "call-request" {
		t.Fatalf("received call message = %q, want call-request", got)
	}
	frame := make([]byte, mediaFrameHeaderSize+3)
	frame[0] = 1
	frame[1] = 1
	copy(frame[mediaFrameHeaderSize:], []byte{4, 5, 6})
	if err := a.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send binary media frame: %v", err)
	}
	_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
	messageType, received, err := b.ReadMessage()
	if err != nil {
		t.Fatalf("read relayed media frame: %v", err)
	}
	if messageType != websocket.BinaryMessage {
		t.Fatalf("relayed message type = %d, want binary", messageType)
	}
	if string(received) != string(frame) {
		t.Fatal("relayed media frame did not match sender payload")
	}
}

func TestHTTPSRoutesServePageAndAssets(t *testing.T) {
	application, err := newApp(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	handler := application.routes()
	for _, asset := range []struct {
		path        string
		contentType string
	}{
		{path: "/", contentType: "text/html"},
		{path: "/style.css", contentType: "text/css"},
		{path: "/app.js", contentType: "text/javascript"},
		{path: "/audio-capture.js", contentType: "text/javascript"},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, asset.path, nil))
		if response.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", asset.path, response.Code, http.StatusOK)
		}
		if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, asset.contentType) {
			t.Errorf("GET %s Content-Type = %q, want prefix %q", asset.path, contentType, asset.contentType)
		}
	}
}

func TestGeneratedCertificateIncludesLoopbackAndCanBeExported(t *testing.T) {
	cert, err := serverCertificate()
	if err != nil {
		t.Fatalf("generate certificate: %v", err)
	}
	parsed, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("parse generated certificate: %v", err)
	}
	if len(parsed.DNSNames) == 0 || parsed.DNSNames[0] != "localhost" {
		t.Fatalf("DNS SANs = %v, want localhost", parsed.DNSNames)
	}
	foundLoopback := false
	for _, ip := range parsed.IPAddresses {
		if ip.Equal(net.ParseIP("127.0.0.1")) {
			foundLoopback = true
			break
		}
	}
	if !foundLoopback {
		t.Fatalf("IP SANs = %v, want 127.0.0.1", parsed.IPAddresses)
	}

	certPath := filepath.Join(t.TempDir(), "server.crt")
	keyPath := filepath.Join(t.TempDir(), "server.key")
	if err := exportCertificate(cert, certPath); err != nil {
		t.Fatalf("export certificate: %v", err)
	}
	if err := exportPrivateKey(cert, keyPath); err != nil {
		t.Fatalf("export private key: %v", err)
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatalf("read exported certificate: %v", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatal("exported file does not contain a PEM certificate")
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read exported private key: %v", err)
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("exported certificate and key do not match: %v", err)
	}
}

func newTestPeer(t *testing.T, role string) (*peer, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate device key: %v", err)
	}
	publicKeyDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("encode device public key: %v", err)
	}
	return newTestPeerWithKey(t, role, publicKeyDER)
}

func newTestPeerWithKey(t *testing.T, role string, publicKeyDER []byte) (*peer, []byte) {
	t.Helper()
	fingerprint := sha256.Sum256(publicKeyDER)
	return &peer{
		role: role,
		uid:  hex.EncodeToString(fingerprint[:]),
		send: make(chan outboundMessage, 32),
	}, publicKeyDER
}

func readEnvelope(t *testing.T, queue <-chan outboundMessage) envelope {
	t.Helper()
	var message envelope
	outbound := <-queue
	if outbound.messageType != websocket.TextMessage {
		t.Fatalf("queued message type = %d, want text", outbound.messageType)
	}
	if err := json.Unmarshal(outbound.data, &message); err != nil {
		t.Fatalf("decode queued message: %v", err)
	}
	return message
}

func dialAuthenticatedPeer(t *testing.T, serverURL, role string, key *ecdsa.PrivateKey) (*websocket.Conn, error) {
	t.Helper()
	publicKeyDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	parsedURL, err := url.Parse(serverURL)
	if err != nil {
		return nil, err
	}
	parsedURL.Scheme = "wss"
	parsedURL.Path = "/ws"
	query := parsedURL.Query()
	query.Set("role", role)
	query.Set("key", base64.StdEncoding.EncodeToString(publicKeyDER))
	parsedURL.RawQuery = query.Encode()
	dialer := *websocket.DefaultDialer
	dialer.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	headers := http.Header{"Origin": []string{serverURL}}
	conn, _, err := dialer.Dial(parsedURL.String(), headers)
	if err != nil {
		return nil, err
	}
	var challenge envelope
	if err := conn.ReadJSON(&challenge); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var challengePayload struct {
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(challenge.Payload, &challengePayload); err != nil {
		_ = conn.Close()
		return nil, err
	}
	nonce, err := base64.StdEncoding.DecodeString(challengePayload.Nonce)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	digest := sha256.Sum256(nonce)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	if err := conn.WriteJSON(envelope{
		Type:    "authenticate",
		Payload: mustJSON(map[string]string{"signature": base64.StdEncoding.EncodeToString(signature)}),
	}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func readWebSocketEnvelope(t *testing.T, conn *websocket.Conn) envelope {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var message envelope
	if err := conn.ReadJSON(&message); err != nil {
		t.Fatalf("read WebSocket message: %v", err)
	}
	return message
}

func TestRegistryRejectsTamperedDeviceFingerprint(t *testing.T) {
	_, publicKeyDER := newTestPeer(t, "A")
	fingerprint := sha256.Sum256(publicKeyDER)
	registry := map[string]any{
		"version": 1,
		"devices": map[string]any{
			"wrong-fingerprint": map[string]any{
				"uid":       "wrong-fingerprint",
				"publicKey": base64.StdEncoding.EncodeToString(publicKeyDER),
				"role":      "A",
			},
		},
	}
	data, err := json.Marshal(registry)
	if err != nil {
		t.Fatalf("encode registry: %v", err)
	}
	path := filepath.Join(t.TempDir(), "peers.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("write registry: %v", err)
	}
	if _, err := newRoomHub(path); err == nil {
		t.Fatalf("registry with mismatched fingerprint %s was accepted", hex.EncodeToString(fingerprint[:]))
	}
}
