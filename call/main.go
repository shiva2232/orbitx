package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

//go:embed web
var webFiles embed.FS

const (
	maxControlMessageSize = 64 << 10
	maxMediaFrameSize     = 512 << 10
	mediaFrameHeaderSize  = 10
	roomLifetime          = 24 * time.Hour
)

var allowedMessageTypes = map[string]bool{
	"call-request": true,
	"call-accept":  true,
	"call-reject":  true,
	"call-end":     true,
	"media-ready":  true,
	"media-reset":  true,
	"chat":         true,
}

type envelope struct {
	Type    string          `json:"type"`
	FromUID string          `json:"fromUID,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type peer struct {
	role   string
	uid    string
	pairID string
	conn   *websocket.Conn
	send   chan outboundMessage
}

type outboundMessage struct {
	messageType int
	data        []byte
}

type room struct {
	peers        map[string]*peer
	lastActivity time.Time
	callActive   bool
}

type roomHub struct {
	mu           sync.Mutex
	rooms        map[string]*room
	devices      map[string]*deviceRecord
	pending      map[string]*peer
	pendingOrder []string
	registryFile string
}

type deviceRecord struct {
	UID        string `json:"uid"`
	PublicKey  string `json:"publicKey"`
	Role       string `json:"role"`
	PairID     string `json:"pairID,omitempty"`
	PartnerUID string `json:"partnerUID,omitempty"`
}

type app struct {
	hub      *roomHub
	static   http.Handler
	upgrader websocket.Upgrader
}

func newApp(registryFile string) (*app, error) {
	static, err := fs.Sub(webFiles, "web")
	if err != nil {
		return nil, fmt.Errorf("load embedded web assets: %w", err)
	}
	hub, err := newRoomHub(registryFile)
	if err != nil {
		return nil, err
	}
	return &app{
		hub:    hub,
		static: http.FileServer(http.FS(static)),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin:     sameOrigin,
		},
	}, nil
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", a.websocket)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path.Ext(r.URL.Path) {
		case ".css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case ".js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		}
		a.static.ServeHTTP(w, r)
	}))
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self' wss:; img-src 'self' data:; media-src 'self' blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(self), microphone=(self)")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := r.URL.Parse(origin)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, r.Host)
}

func (a *app) websocket(w http.ResponseWriter, r *http.Request) {
	role := r.URL.Query().Get("role")
	publicKeyBase64 := r.URL.Query().Get("key")
	publicKeyDER, err := base64.StdEncoding.DecodeString(publicKeyBase64)
	if (role != "A" && role != "B") || err != nil || len(publicKeyDER) > 512 {
		http.Error(w, "invalid role or device key", http.StatusBadRequest)
		return
	}
	publicKey, ok := parseDevicePublicKey(publicKeyDER)
	if !ok {
		http.Error(w, "unsupported device key", http.StatusBadRequest)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "request origin is not allowed", http.StatusForbidden)
		return
	}

	conn, err := a.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(maxControlMessageSize)
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		rejectWebSocket(conn, "could not authenticate device")
		log.Printf("generate device challenge: %v", err)
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := conn.WriteJSON(envelope{
		Type:    "auth-challenge",
		Payload: mustJSON(map[string]string{"nonce": base64.StdEncoding.EncodeToString(nonce)}),
	}); err != nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	_, data, err := conn.ReadMessage()
	var authentication envelope
	if err != nil || json.Unmarshal(data, &authentication) != nil || authentication.Type != "authenticate" {
		rejectWebSocket(conn, "device authentication failed")
		return
	}
	var authPayload struct {
		Signature string `json:"signature"`
	}
	if json.Unmarshal(authentication.Payload, &authPayload) != nil {
		rejectWebSocket(conn, "device authentication failed")
		return
	}
	signature, err := base64.StdEncoding.DecodeString(authPayload.Signature)
	if err != nil || !verifyDeviceSignature(publicKey, nonce, signature) {
		rejectWebSocket(conn, "device authentication failed")
		return
	}
	fingerprint := sha256.Sum256(publicKeyDER)
	p := &peer{
		role: role,
		uid:  hex.EncodeToString(fingerprint[:]),
		conn: conn,
		send: make(chan outboundMessage, 32),
	}
	if err := a.hub.connect(p, publicKeyDER); err != nil {
		a.hub.leave(p)
		rejectWebSocket(conn, err.Error())
		return
	}
	go p.writePump()
	p.readPump(a.hub)
}

func rejectWebSocket(conn *websocket.Conn, message string) {
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = conn.WriteJSON(envelope{
		Type:    "auth-error",
		Payload: mustJSON(map[string]string{"message": message}),
	})
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, message), time.Now().Add(time.Second))
	_ = conn.Close()
}

func parseDevicePublicKey(der []byte) (*ecdsa.PublicKey, bool) {
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, false
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	return key, ok && key.Curve.Params().Name == elliptic.P256().Params().Name
}

func verifyDeviceSignature(key *ecdsa.PublicKey, nonce, signature []byte) bool {
	if len(signature) != 64 {
		return false
	}
	digest := sha256.Sum256(nonce)
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	return ecdsa.Verify(key, digest[:], r, s)
}

func newRoomHub(registryFile string) (*roomHub, error) {
	devices, err := loadDeviceRegistry(registryFile)
	if err != nil {
		return nil, err
	}
	return &roomHub{
		rooms:        make(map[string]*room),
		devices:      devices,
		pending:      make(map[string]*peer),
		registryFile: registryFile,
	}, nil
}

func loadDeviceRegistry(file string) (map[string]*deviceRecord, error) {
	devices := make(map[string]*deviceRecord)
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return devices, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read device registry %q: %w", file, err)
	}
	var registry struct {
		Version int                      `json:"version"`
		Devices map[string]*deviceRecord `json:"devices"`
	}
	if err := json.Unmarshal(data, &registry); err != nil {
		return nil, fmt.Errorf("parse device registry %q: %w", file, err)
	}
	if registry.Version != 1 || registry.Devices == nil {
		return nil, fmt.Errorf("unsupported or invalid device registry %q", file)
	}
	for uid, device := range registry.Devices {
		if device == nil || device.UID != uid || (device.Role != "A" && device.Role != "B") {
			return nil, fmt.Errorf("invalid device record %q in registry", uid)
		}
		publicKeyDER, err := base64.StdEncoding.DecodeString(device.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("invalid public key for device %q", uid)
		}
		if _, ok := parseDevicePublicKey(publicKeyDER); !ok {
			return nil, fmt.Errorf("unsupported public key for device %q", uid)
		}
		fingerprint := sha256.Sum256(publicKeyDER)
		if uid != hex.EncodeToString(fingerprint[:]) {
			return nil, fmt.Errorf("public key fingerprint mismatch for device %q", uid)
		}
		if (device.PairID == "") != (device.PartnerUID == "") {
			return nil, fmt.Errorf("incomplete pairing for device %q", uid)
		}
		devices[uid] = device
	}
	pairMembers := make(map[string]int)
	for uid, device := range devices {
		if device.PairID == "" {
			continue
		}
		pairMembers[device.PairID]++
		partner := devices[device.PartnerUID]
		if partner == nil || partner.PartnerUID != uid || partner.PairID != device.PairID || partner.Role == device.Role {
			return nil, fmt.Errorf("invalid partner record for device %q", uid)
		}
	}
	for pairID, count := range pairMembers {
		if count != 2 {
			return nil, fmt.Errorf("pair %q has %d devices; expected 2", pairID, count)
		}
	}
	return devices, nil
}

func (h *roomHub) saveRegistryLocked() error {
	registry := struct {
		Version int                      `json:"version"`
		Devices map[string]*deviceRecord `json:"devices"`
	}{Version: 1, Devices: h.devices}
	data, err := json.MarshalIndent(registry, "", "  ")
	if err != nil {
		return fmt.Errorf("encode device registry: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(h.registryFile), 0700); err != nil {
		return fmt.Errorf("create device registry directory: %w", err)
	}
	if err := os.WriteFile(h.registryFile, data, 0600); err != nil {
		return fmt.Errorf("write device registry %q: %w", h.registryFile, err)
	}
	if err := os.Chmod(h.registryFile, 0600); err != nil {
		return fmt.Errorf("restrict device registry permissions: %w", err)
	}
	return nil
}

func (h *roomHub) connect(p *peer, publicKeyDER []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	record, exists := h.devices[p.uid]
	if exists {
		storedKey, err := base64.StdEncoding.DecodeString(record.PublicKey)
		if err != nil || !bytes.Equal(storedKey, publicKeyDER) {
			return errors.New("pinned device key does not match")
		}
		if record.PairID != "" {
			return h.attachPinnedDeviceLocked(p, record)
		}
		if record.Role != p.role {
			return fmt.Errorf("this waiting device is pinned as role %s", record.Role)
		}
		if h.pending[p.uid] != nil {
			return errors.New("this device is already waiting for a peer")
		}
	} else {
		record = &deviceRecord{
			UID:       p.uid,
			PublicKey: base64.StdEncoding.EncodeToString(publicKeyDER),
			Role:      p.role,
		}
		h.devices[p.uid] = record
		if err := h.saveRegistryLocked(); err != nil {
			delete(h.devices, p.uid)
			return err
		}
	}

	h.pending[p.uid] = p
	h.pendingOrder = append(h.pendingOrder, p.uid)
	if !enqueue(p, envelope{Type: "pair-waiting"}) {
		delete(h.pending, p.uid)
		h.removePendingOrderLocked(p.uid)
		return errors.New("could not initialize waiting session")
	}

	for _, pendingUID := range h.pendingOrder {
		other := h.pending[pendingUID]
		if other == nil || other == p || other.role == p.role {
			continue
		}
		otherRecord := h.devices[other.uid]
		if otherRecord == nil || otherRecord.PairID != "" {
			continue
		}
		return h.pairDevicesLocked(p, record, other, otherRecord)
	}
	return nil
}

func (h *roomHub) pairDevicesLocked(a *peer, aRecord *deviceRecord, b *peer, bRecord *deviceRecord) error {
	pairID, err := randomHex(16)
	if err != nil {
		return fmt.Errorf("create automatic pair ID: %w", err)
	}
	aRecord.PairID, aRecord.PartnerUID = pairID, b.uid
	bRecord.PairID, bRecord.PartnerUID = pairID, a.uid
	if err := h.saveRegistryLocked(); err != nil {
		aRecord.PairID, aRecord.PartnerUID = "", ""
		bRecord.PairID, bRecord.PartnerUID = "", ""
		return err
	}

	r := &room{
		peers:        map[string]*peer{a.role: a, b.role: b},
		lastActivity: time.Now(),
	}
	h.rooms[pairID] = r
	a.pairID, b.pairID = pairID, pairID
	delete(h.pending, a.uid)
	delete(h.pending, b.uid)
	h.removePendingOrderLocked(a.uid)
	h.removePendingOrderLocked(b.uid)
	for _, current := range []*peer{a, b} {
		_ = enqueue(current, envelope{Type: "pair-ready"})
		_ = enqueue(current, envelope{Type: "room-ready"})
		other := r.peers[oppositeRole(current.role)]
		_ = enqueue(current, envelope{
			Type:    "peer-status",
			Payload: mustJSON(map[string]any{"connected": true, "uid": other.uid}),
		})
	}
	return nil
}

func (h *roomHub) attachPinnedDeviceLocked(p *peer, record *deviceRecord) error {
	r := h.rooms[record.PairID]
	if r == nil {
		r = &room{peers: make(map[string]*peer, 2), lastActivity: time.Now()}
		h.rooms[record.PairID] = r
	}
	if r.peers[p.role] != nil {
		return errors.New("this paired device is already connected")
	}
	p.pairID = record.PairID
	r.peers[p.role] = p
	r.lastActivity = time.Now()
	_ = enqueue(p, envelope{Type: "pair-ready"})
	_ = enqueue(p, envelope{Type: "room-ready"})
	other := r.peers[oppositeRole(p.role)]
	_ = enqueue(p, envelope{
		Type:    "peer-status",
		Payload: mustJSON(map[string]any{"connected": other != nil, "uid": peerUID(other)}),
	})
	if other != nil {
		_ = enqueue(other, envelope{
			Type:    "peer-status",
			Payload: mustJSON(map[string]any{"connected": true, "uid": p.uid}),
		})
	}
	return nil
}

func peerUID(p *peer) string {
	if p == nil {
		return ""
	}
	return p.uid
}

func (h *roomHub) removePendingOrderLocked(uid string) {
	for i, pendingUID := range h.pendingOrder {
		if pendingUID == uid {
			h.pendingOrder = append(h.pendingOrder[:i], h.pendingOrder[i+1:]...)
			return
		}
	}
}

func (h *roomHub) relay(from *peer, message envelope) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[from.pairID]
	if r == nil || r.peers[from.role] != from {
		return
	}
	r.lastActivity = time.Now()
	switch message.Type {
	case "call-request", "call-accept":
		r.callActive = true
	case "call-reject", "call-end":
		r.callActive = false
	}
	if other := r.peers[oppositeRole(from.role)]; other != nil {
		message.FromUID = from.uid
		_ = enqueue(other, message)
	}
}

func (h *roomHub) relayMedia(from *peer, data []byte) {
	if !validMediaFrame(data) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[from.pairID]
	if r == nil || !r.callActive || r.peers[from.role] != from {
		return
	}
	r.lastActivity = time.Now()
	other := r.peers[oppositeRole(from.role)]
	if other == nil {
		return
	}
	enqueueMedia(other, data)
}

func validMediaFrame(data []byte) bool {
	if len(data) < mediaFrameHeaderSize || len(data) > maxMediaFrameSize {
		return false
	}
	switch data[0] {
	case 1:
		return data[1]&^byte(1) == 0
	case 2:
		return data[1] == 0
	default:
		return false
	}
}

func (h *roomHub) leave(p *peer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pending[p.uid] == p {
		delete(h.pending, p.uid)
		h.removePendingOrderLocked(p.uid)
		return
	}
	r := h.rooms[p.pairID]
	if r == nil || r.peers[p.role] != p {
		return
	}
	delete(r.peers, p.role)
	r.callActive = false
	r.lastActivity = time.Now()
	if other := r.peers[oppositeRole(p.role)]; other != nil {
		_ = enqueue(other, envelope{
			Type: "peer-status",
			Payload: mustJSON(map[string]any{
				"connected": false,
				"uid":       p.uid,
			}),
		})
	}
}

func (h *roomHub) prune() {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for range ticker.C {
		cutoff := time.Now().Add(-roomLifetime)
		h.pruneInactiveRooms(cutoff)
	}
}

func (h *roomHub) pruneInactiveRooms(cutoff time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, r := range h.rooms {
		if len(r.peers) == 0 && r.lastActivity.Before(cutoff) {
			delete(h.rooms, id)
		}
	}
}

func (p *peer) readPump(h *roomHub) {
	defer func() {
		h.leave(p)
		_ = p.conn.Close()
	}()
	p.conn.SetReadLimit(maxMediaFrameSize)
	_ = p.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	p.conn.SetPongHandler(func(string) error {
		return p.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	})
	for {
		messageType, data, err := p.conn.ReadMessage()
		if err != nil {
			return
		}
		if messageType == websocket.BinaryMessage {
			h.relayMedia(p, data)
			continue
		}
		if messageType != websocket.TextMessage || len(data) > maxControlMessageSize {
			continue
		}
		var message envelope
		if json.Unmarshal(data, &message) != nil || !allowedMessageTypes[message.Type] {
			continue
		}
		h.relay(p, message)
	}
}

func (p *peer) writePump() {
	ticker := time.NewTicker(25 * time.Second)
	defer func() {
		ticker.Stop()
		_ = p.conn.Close()
	}()
	for {
		select {
		case message, ok := <-p.send:
			_ = p.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if !ok {
				_ = p.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := p.conn.WriteMessage(message.messageType, message.data); err != nil {
				return
			}
		case <-ticker.C:
			_ = p.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := p.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func enqueue(p *peer, message envelope) bool {
	data, err := json.Marshal(message)
	if err != nil {
		return false
	}
	select {
	case p.send <- outboundMessage{messageType: websocket.TextMessage, data: data}:
		return true
	default:
		_ = p.conn.Close()
		return false
	}
}

func enqueueMedia(p *peer, data []byte) bool {
	if len(p.send) >= cap(p.send)-8 {
		return false
	}
	select {
	case p.send <- outboundMessage{messageType: websocket.BinaryMessage, data: data}:
		return true
	default:
		return false
	}
}

func oppositeRole(role string) string {
	if role == "A" {
		return "B"
	}
	return "A"
}

func mustJSON(value any) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}

func randomHex(bytes int) (string, error) {
	data := make([]byte, bytes)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}

func validDNSName(name string) bool {
	name = strings.TrimSuffix(name, ".")
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') &&
				(character < 'A' || character > 'Z') &&
				(character < '0' || character > '9') &&
				character != '-' {
				return false
			}
		}
	}
	return true
}

func serverCertificate() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate TLS key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate TLS serial: %w", err)
	}
	now := time.Now()
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{Organization: []string{"OrbitX Call (temporary certificate)"}},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(30 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	if hostname, err := os.Hostname(); err == nil && hostname != "" && hostname != "localhost" && validDNSName(hostname) {
		template.DNSNames = append(template.DNSNames, strings.TrimSuffix(hostname, "."))
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("enumerate network interfaces: %w", err)
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch value := addr.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip != nil && !ip.IsUnspecified() && !ip.IsMulticast() {
				template.IPAddresses = append(template.IPAddresses, ip)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("create TLS certificate: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("marshal TLS key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("load temporary TLS certificate: %w", err)
	}
	return cert, nil
}

func loadCertificate(certFile, keyFile string) (tls.Certificate, bool, error) {
	if (certFile == "") != (keyFile == "") {
		return tls.Certificate{}, false, errors.New("both -cert and -key must be provided")
	}
	if certFile == "" {
		cert, err := serverCertificate()
		return cert, true, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, false, fmt.Errorf("load TLS certificate: %w", err)
	}
	return cert, false, nil
}

func exportCertificate(cert tls.Certificate, certFile string) error {
	if certFile == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(certFile), 0755); err != nil {
		return fmt.Errorf("create certificate directory: %w", err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	if err := os.WriteFile(certFile, data, 0644); err != nil {
		return fmt.Errorf("write certificate %q: %w", certFile, err)
	}
	return nil
}

func exportPrivateKey(cert tls.Certificate, keyFile string) error {
	if keyFile == "" {
		return nil
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		return fmt.Errorf("encode generated private key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(keyFile), 0700); err != nil {
		return fmt.Errorf("create private key directory: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	file, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("write private key %q: %w", keyFile, err)
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return fmt.Errorf("restrict private key permissions: %w", err)
	}
	written, writeErr := file.Write(keyPEM)
	if writeErr == nil && written != len(keyPEM) {
		writeErr = errors.New("short write")
	}
	if writeErr != nil {
		_ = file.Close()
		return fmt.Errorf("write private key %q: %w", keyFile, writeErr)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close private key %q: %w", keyFile, err)
	}
	return nil
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func main() {
	addr := flag.String("addr", envOr("CALL_ADDR", "0.0.0.0:8443"), "HTTPS listen address")
	certFile := flag.String("cert", os.Getenv("CALL_TLS_CERT"), "TLS certificate PEM path")
	keyFile := flag.String("key", os.Getenv("CALL_TLS_KEY"), "TLS private key PEM path")
	exportCert := flag.String("export-cert", "", "write the generated self-signed certificate PEM for manual client trust")
	exportKey := flag.String("export-key", "", "write the generated private key PEM to a server-only file")
	registryFile := flag.String("peers-file", envOr("CALL_PEERS_FILE", "peers.json"), "persistent TOFU device and pairing registry")
	flag.Parse()

	cert, temporary, err := loadCertificate(*certFile, *keyFile)
	if err != nil {
		log.Fatal(err)
	}
	if (*exportCert == "") != (*exportKey == "") {
		log.Fatal("-export-cert and -export-key must be provided together")
	}
	if *exportCert != "" && !temporary {
		log.Fatal("-export-cert and -export-key can only be used when -cert and -key are omitted")
	}
	if err := exportCertificate(cert, *exportCert); err != nil {
		log.Fatal(err)
	}
	if err := exportPrivateKey(cert, *exportKey); err != nil {
		log.Fatal(err)
	}
	application, err := newApp(*registryFile)
	if err != nil {
		log.Fatal(err)
	}
	go application.hub.prune()

	server := &http.Server{
		Addr:              *addr,
		Handler:           application.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		},
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("listen on %s: %v", *addr, err)
	}
	if temporary {
		if *exportCert != "" {
			log.Printf("self-signed certificate written to %s; private key written to %s; trust only the certificate on clients", *exportCert, *exportKey)
		} else {
			log.Printf("using temporary self-signed TLS certificate; use -export-cert and -export-key to save the generated pair")
		}
	}
	log.Printf("TOFU device pins and automatic pairings are stored in %s", *registryFile)
	log.Printf("browser-compressed audio/video is relayed through the authenticated WebSocket session")
	log.Printf("OrbitX Call is listening at https://%s", listener.Addr())
	log.Fatal(server.Serve(tls.NewListener(listener, server.TLSConfig)))
}
