package device

import (
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

func TestPeerEndpointUpdateDuringRetryKeepsPeersAndReconnectsBothWays(t *testing.T) {
	goroutineLeakCheck(t)
	pair := genTestPair(t, true)
	retryNotified := make(chan struct{}, 1)
	pair[1].dev.HandshakeInitiationAllowed = func() bool { return true }
	pair[0].dev.HandshakeInitiationAllowed = func() bool { return false }
	pair[1].dev.OnHandshakeRetry = func() {
		select {
		case retryNotified <- struct{}{}:
		default:
		}
	}

	peerKey := func(dev *Device) NoisePublicKey {
		dev.peers.RLock()
		defer dev.peers.RUnlock()
		for key := range dev.peers.keyMap {
			return key
		}
		return NoisePublicKey{}
	}
	publicKey1 := peerKey(pair[1].dev)
	publicKey0 := peerKey(pair[0].dev)
	if publicKey1 == (NoisePublicKey{}) || publicKey0 == (NoisePublicKey{}) {
		t.Fatal("configured peer not found")
	}

	configureEndpoint := func(dev *Device, publicKey NoisePublicKey, endpoint string, allowedIP string, keepalive bool) error {
		config := []string{
			"public_key", hex.EncodeToString(publicKey[:]),
			"endpoint", endpoint,
			"replace_allowed_ips", "true",
			"allowed_ip", allowedIP,
		}
		if keepalive {
			config = append(config, "persistent_keepalive_interval", "15")
		}
		return dev.IpcSet(uapiCfg(config...))
	}

	if err := configureEndpoint(pair[1].dev, publicKey1, "127.0.0.1:1", pair[0].ip.String()+"/32", true); err != nil {
		t.Fatalf("configure stale endpoint: %v", err)
	}
	if err := configureEndpoint(pair[0].dev, publicKey0, "127.0.0.1:1", pair[1].ip.String()+"/32", false); err != nil {
		t.Fatalf("configure stale reverse endpoint: %v", err)
	}
	peer1 := pair[1].dev.LookupPeer(publicKey1)
	peer0 := pair[0].dev.LookupPeer(publicKey0)
	if peer1 == nil || peer0 == nil {
		t.Fatal("peer was not created for stale endpoint")
	}

	waitForPeerCondition(t, func() bool {
		return peer1.timers.retransmitHandshake.IsPending()
	})
	peer1.handshake.mutex.Lock()
	peer1.handshake.lastSentHandshake = time.Now().Add(-(RekeyTimeout + time.Second))
	peer1.handshake.mutex.Unlock()
	peer1.timers.retransmitHandshake.Mod(time.Millisecond)
	waitForPeerCondition(t, func() bool {
		return peer1.timers.handshakeAttempts.Load() > 0 &&
			peer1.timers.retransmitHandshake.IsPending()
	})
	select {
	case <-retryNotified:
	case <-time.After(2 * time.Second):
		t.Fatal("handshake retry did not notify the endpoint refresh handler")
	}

	newEndpoint := fmt.Sprintf("127.0.0.1:%d", pair[0].dev.net.port)
	reverseEndpoint := fmt.Sprintf("127.0.0.1:%d", pair[1].dev.net.port)
	updateStartedAt := time.Now()
	if err := configureEndpoint(pair[1].dev, publicKey1, newEndpoint, pair[0].ip.String()+"/32", false); err != nil {
		t.Fatalf("configure updated endpoint: %v", err)
	}
	if err := configureEndpoint(pair[0].dev, publicKey0, reverseEndpoint, pair[1].ip.String()+"/32", false); err != nil {
		t.Fatalf("configure updated reverse endpoint: %v", err)
	}
	if got := pair[1].dev.LookupPeer(publicKey1); got != peer1 {
		t.Fatal("endpoint update replaced the peer while retry was active")
	}
	if got := pair[0].dev.LookupPeer(publicKey0); got != peer0 {
		t.Fatal("reverse endpoint update replaced the peer")
	}
	if !peer1.isRunning.Load() || !peer0.isRunning.Load() {
		t.Fatal("endpoint update stopped one of the active peers")
	}
	peer1.endpoint.Lock()
	gotEndpoint := peer1.endpoint.val.DstToString()
	peer1.endpoint.Unlock()
	if gotEndpoint != newEndpoint {
		t.Fatalf("updated peer endpoint = %q, want %q", gotEndpoint, newEndpoint)
	}
	peer0.endpoint.Lock()
	gotReverseEndpoint := peer0.endpoint.val.DstToString()
	peer0.endpoint.Unlock()
	if gotReverseEndpoint != reverseEndpoint {
		t.Fatalf("updated reverse endpoint = %q, want %q", gotReverseEndpoint, reverseEndpoint)
	}
	startHandshakes := make(chan struct{})
	handshakeErrors := make(chan error, 2)
	for _, peer := range []*Peer{peer1, peer0} {
		go func(peer *Peer) {
			<-startHandshakes
			handshakeErrors <- peer.SendHandshakeInitiationNow()
		}(peer)
	}
	close(startHandshakes)
	for range 2 {
		if err := <-handshakeErrors; err != nil {
			t.Fatalf("send handshake after endpoint update: %v", err)
		}
	}
	deadline := updateStartedAt.Add(time.Second)
	for peer1.lastHandshakeNano.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if peer1.lastHandshakeNano.Load() == 0 {
		t.Fatal("first device did not complete a handshake within one second of endpoint update")
	}
	for peer0.lastHandshakeNano.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if peer0.lastHandshakeNano.Load() == 0 {
		t.Fatal("receiver did not complete the handshake within one second")
	}

	pair.Send(t, Ping, nil)
	pair.Send(t, Pong, nil)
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
