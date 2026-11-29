package device

import (
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

func TestPeerEndpointUpdateCancelsRetryAndConnects(t *testing.T) {
	goroutineLeakCheck(t)
	pair := genTestPair(t, true)
	retryNotified := make(chan struct{}, 1)
	pair[1].dev.OnHandshakeRetry = func() {
		select {
		case retryNotified <- struct{}{}:
		default:
		}
	}

	pair[1].dev.peers.RLock()
	var publicKey NoisePublicKey
	for key := range pair[1].dev.peers.keyMap {
		publicKey = key
		break
	}
	pair[1].dev.peers.RUnlock()
	if publicKey == (NoisePublicKey{}) {
		t.Fatal("configured peer not found")
	}

	configureEndpoint := func(endpoint string) error {
		return pair[1].dev.IpcSet(uapiCfg(
			"replace_peers", "true",
			"public_key", hex.EncodeToString(publicKey[:]),
			"endpoint", endpoint,
			"replace_allowed_ips", "true",
			"allowed_ip", pair[0].ip.String()+"/32",
			"persistent_keepalive_interval", "15",
		))
	}

	if err := configureEndpoint("127.0.0.1:1"); err != nil {
		t.Fatalf("configure stale endpoint: %v", err)
	}
	oldPeer := pair[1].dev.LookupPeer(publicKey)
	if oldPeer == nil {
		t.Fatal("peer was not created for stale endpoint")
	}

	waitForPeerCondition(t, func() bool {
		return oldPeer.timers.retransmitHandshake.IsPending()
	})
	oldPeer.handshake.mutex.Lock()
	oldPeer.handshake.lastSentHandshake = time.Now().Add(-(RekeyTimeout + time.Second))
	oldPeer.handshake.mutex.Unlock()
	oldPeer.timers.retransmitHandshake.Mod(time.Millisecond)
	waitForPeerCondition(t, func() bool {
		return oldPeer.timers.handshakeAttempts.Load() > 0 &&
			oldPeer.timers.retransmitHandshake.IsPending()
	})
	select {
	case <-retryNotified:
	case <-time.After(2 * time.Second):
		t.Fatal("handshake retry did not notify the endpoint refresh handler")
	}

	newEndpoint := fmt.Sprintf("127.0.0.1:%d", pair[0].dev.net.port)
	if err := configureEndpoint(newEndpoint); err != nil {
		t.Fatalf("configure updated endpoint: %v", err)
	}
	newPeer := pair[1].dev.LookupPeer(publicKey)
	if newPeer == nil || newPeer == oldPeer {
		t.Fatal("updated endpoint did not replace the retrying peer")
	}
	if oldPeer.isRunning.Load() || oldPeer.timers.retransmitHandshake.IsPending() {
		t.Fatal("old peer retry timer remained active after endpoint replacement")
	}
	newPeer.endpoint.Lock()
	gotEndpoint := newPeer.endpoint.val.DstToString()
	newPeer.endpoint.Unlock()
	if gotEndpoint != newEndpoint {
		t.Fatalf("new peer endpoint = %q, want %q", gotEndpoint, newEndpoint)
	}

	pair.Send(t, Ping, nil)
}

func waitForPeerCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for peer state")
}
