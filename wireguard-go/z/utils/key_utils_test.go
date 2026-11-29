package utils

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

	for _, test := range []struct {
		name string
		ip   string
		port float64
		want string
	}{
		{name: "ip change", ip: "198.51.100.11", port: 1234, want: "198.51.100.11:1234"},
		{name: "port change", ip: "198.51.100.10", port: 2345, want: "198.51.100.10:2345"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var appliedConfig string
			keyUtils := &KeyUtils{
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
				OnStartVPN: func(config string) {
					appliedConfig = config
				},
			}

			keyUtils.updatePeer(map[string]interface{}{
				"publicIp":           test.ip,
				"publicPort":         test.port,
				"wireguardPublicKey": peerKey,
			}, "pairings/test/master")

			if !strings.Contains(appliedConfig, "replace_peers=true\n") {
				t.Fatal("endpoint change did not replace the configured peer")
			}
			if !strings.Contains(appliedConfig, "endpoint="+test.want+"\n") {
				t.Fatalf("applied config has wrong endpoint:\n%s", appliedConfig)
			}
		})
	}
}

func TestRefreshPeerEndpointAfterHandshakeRetry(t *testing.T) {
	peerKeyBytes := make([]byte, 32)
	peerKeyBytes[0] = 1
	peerKey := base64.StdEncoding.EncodeToString(peerKeyBytes)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pairings/test/master.json") {
			t.Errorf("Firebase path = %q, want suffix %q", r.URL.Path, "/pairings/test/master.json")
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
	keyUtils := &KeyUtils{
		db:         dbClient,
		uuid:       "test",
		privateKey: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		peer:       &models.SignalingPeer{PublicIP: "198.51.100.10", PublicPort: 42000, WireguardPublicKey: peerKey},
		current:    &models.SignalingPeer{PublicIP: "198.51.100.20", PublicPort: 43000},
		OnStartVPN: func(config string) { appliedConfig = config },
	}

	keyUtils.RefreshPeerEndpoint()

	if !strings.Contains(appliedConfig, "endpoint=203.0.113.25:53000\n") {
		t.Fatalf("Firebase refresh did not apply the current peer endpoint:\n%s", appliedConfig)
	}
	if keyUtils.peer.PublicIP != "203.0.113.25" || keyUtils.peer.PublicPort != 53000 {
		t.Fatalf("cached peer endpoint = %s:%d, want 203.0.113.25:53000",
			keyUtils.peer.PublicIP, keyUtils.peer.PublicPort)
	}
}
