package utils

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	firebase "firebase.google.com/go/v4"
	"golang.zx2c4.com/wireguard/z/models"
)

func TestReadSSEAppliesPutAndPatchEvents(t *testing.T) {
	stream := strings.NewReader(
		": keep-alive\n" +
			"event: put\n" +
			"data: {\"path\":\"/\",\"data\":{\"publicIp\":\"198.51.100.10\",\"publicPort\":1234,\"wireguardPublicKey\":\"peer-key\"}}\n\n" +
			"event: patch\n" +
			"data: {\"path\":\"/\",\"data\":{\"publicPort\":5678}}\n\n" +
			"event: put\n" +
			"data: {\"path\":\"/online\",\"data\":false}\n\n",
	)

	data := make(map[string]interface{})
	err := readSSE(stream, func(eventType string, eventData []byte) error {
		if eventType == "put" || eventType == "patch" {
			var applyErr error
			data, applyErr = applyRTDBEvent(data, eventType, eventData)
			return applyErr
		}
		return nil
	})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("readSSE() error = %v, want EOF", err)
	}

	if got := getString(data, "publicIp"); got != "198.51.100.10" {
		t.Fatalf("publicIp = %q, want %q", got, "198.51.100.10")
	}
	if got := getInt(data, "publicPort"); got != 5678 {
		t.Fatalf("publicPort = %d, want %d", got, 5678)
	}
	if got := getString(data, "wireguardPublicKey"); got != "peer-key" {
		t.Fatalf("wireguardPublicKey = %q, want %q", got, "peer-key")
	}
	if got, ok := data["online"].(bool); !ok || got {
		t.Fatalf("online = %v, want false", data["online"])
	}
}

func TestUpdatePeerReappliesConfigWhenEndpointChanges(t *testing.T) {
	privateKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	peerKeyBytes := make([]byte, 32)
	peerKeyBytes[0] = 1
	peerKey := base64.StdEncoding.EncodeToString(peerKeyBytes)

	changedPeerKeyBytes := make([]byte, 32)
	changedPeerKeyBytes[0] = 2
	changedPeerKey := base64.StdEncoding.EncodeToString(changedPeerKeyBytes)
	for _, test := range []struct {
		name             string
		ip               string
		port             float64
		key              string
		want             string
		replacePeers     bool
		requestHandshake bool
		isHost           bool
		keepalive        int
	}{
		{name: "initiator ip change", ip: "198.51.100.11", port: 1234, key: peerKey, want: "198.51.100.11:1234", requestHandshake: true, isHost: true, keepalive: 15},
		{name: "responder port change", ip: "198.51.100.10", port: 2345, key: peerKey, want: "198.51.100.10:2345"},
		{name: "public key change", ip: "198.51.100.10", port: 1234, key: changedPeerKey, want: "198.51.100.10:1234", replacePeers: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var appliedConfig string
			handshakeRequested := false
			keyUtils := &KeyUtils{
				isHost:     test.isHost,
				privateKey: privateKey,
				peer: &models.SignalingPeer{
					PublicIP:           "198.51.100.10",
					PublicPort:         1234,
					WireguardPublicKey: peerKey,
				},
				current: &models.SignalingPeer{
					PublicIP:   "203.0.113.10",
					PublicPort: 5678,
				},
				OnStartVPN: func(config string) error {
					appliedConfig = config
					return nil
				},
				OnPeerEndpointChanged: func(publicKey [32]byte) error {
					handshakeRequested = true
					if got := base64.StdEncoding.EncodeToString(publicKey[:]); got != test.key {
						t.Errorf("handshake public key = %q, want %q", got, test.key)
					}
					return nil
				},
			}

			keyUtils.updatePeer(map[string]interface{}{
				"publicIp":           test.ip,
				"publicPort":         test.port,
				"wireguardPublicKey": test.key,
			}, "pairings/test/master")

			if got := strings.Contains(appliedConfig, "replace_peers=true\n"); got != test.replacePeers {
				t.Fatalf("replace_peers present = %t, want %t", got, test.replacePeers)
			}
			if !strings.Contains(appliedConfig, "endpoint="+test.want+"\n") {
				t.Fatalf("applied config has wrong endpoint:\n%s", appliedConfig)
			}
			if want := fmt.Sprintf("persistent_keepalive_interval=%d\n", test.keepalive); !strings.Contains(appliedConfig, want) {
				t.Fatalf("applied config lacks %q:\n%s", want, appliedConfig)
			}
			if handshakeRequested != test.requestHandshake {
				t.Fatalf("handshake requested = %t, want %t", handshakeRequested, test.requestHandshake)
			}
		})
	}
}

func TestRefreshPeerEndpointAfterHandshakeRetry(t *testing.T) {
	peerKeyBytes := make([]byte, 32)
	peerKeyBytes[0] = 1
	peerKey := base64.StdEncoding.EncodeToString(peerKeyBytes)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pairings/test/slave.json") {
			t.Errorf("Firebase path = %q, want suffix %q", r.URL.Path, "/pairings/test/slave.json")
		}
		_, _ = io.WriteString(w, `{"publicIp":"203.0.113.25","publicPort":53000,"wireguardPublicKey":"`+peerKey+`"}`)
	}))
	defer server.Close()

	emulatorHost := strings.TrimPrefix(server.URL, "http://")
	emulatorHost = strings.Replace(emulatorHost, "127.0.0.1", "localhost", 1) + "/?ns=test"
	t.Setenv("FIREBASE_DATABASE_EMULATOR_HOST", emulatorHost)
	ctx := t.Context()
	app, err := firebase.NewApp(ctx, &firebase.Config{DatabaseURL: "https://test.firebaseio.com"})
	if err != nil {
		t.Fatalf("initialize Firebase client: %v", err)
	}
	dbClient, err := app.Database(ctx)
	if err != nil {
		t.Fatalf("initialize Firebase database client: %v", err)
	}

	var appliedConfig string
	handshakeRequestedAt := time.Time{}
	keyUtils := &KeyUtils{
		db:         dbClient,
		isHost:     true,
		uuid:       "test",
		privateKey: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		peer:       &models.SignalingPeer{PublicIP: "198.51.100.10", PublicPort: 42000, WireguardPublicKey: peerKey},
		current:    &models.SignalingPeer{PublicIP: "198.51.100.20", PublicPort: 43000},
		OnStartVPN: func(config string) error {
			appliedConfig = config
			return nil
		},
		OnPeerEndpointChanged: func([32]byte) error {
			handshakeRequestedAt = time.Now()
			return nil
		},
	}

	refreshStartedAt := time.Now()
	keyUtils.RefreshPeerEndpoint()

	if handshakeRequestedAt.IsZero() || handshakeRequestedAt.Sub(refreshStartedAt) > time.Second {
		t.Fatal("Firebase peer refresh did not request a handshake within one second")
	}
	if !strings.Contains(appliedConfig, "endpoint=203.0.113.25:53000\n") {
		t.Fatalf("Firebase refresh did not apply the current peer endpoint:\n%s", appliedConfig)
	}
	if strings.Contains(appliedConfig, "replace_peers=true\n") {
		t.Fatal("Firebase endpoint refresh replaced the existing peer")
	}
	if keyUtils.peer.PublicIP != "203.0.113.25" || keyUtils.peer.PublicPort != 53000 {
		t.Fatalf("cached peer endpoint = %s:%d, want 203.0.113.25:53000",
			keyUtils.peer.PublicIP, keyUtils.peer.PublicPort)
	}
}
