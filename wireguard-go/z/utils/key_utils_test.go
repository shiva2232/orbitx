package utils

import (
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"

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
