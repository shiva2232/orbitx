package stun

import (
	"encoding/binary"
	"net"
	"testing"
)

func TestRefreshSendsSharedBindingRequest(t *testing.T) {
	client := NewStunClient()
	calls := 0
	client.sendRequestFunc = func(packet []byte) error {
		calls++
		if len(packet) != 20 || binary.BigEndian.Uint16(packet[:2]) != BindingRequest {
			t.Fatalf("Refresh sent invalid STUN binding request: %x", packet)
		}
		return nil
	}

	if err := client.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("Refresh() sent %d requests, want 1", calls)
	}
}

func TestProcessPacketReportsPortOnlyChanges(t *testing.T) {
	client := NewStunClient()
	var changes []bool
	client.onEndpointChanged = func(_ net.IP, _ int, changed bool) {
		changes = append(changes, changed)
	}

	client.ProcessPacket(stunResponse("198.51.100.10", 40000))
	client.ProcessPacket(stunResponse("198.51.100.10", 40001))
	client.ProcessPacket(stunResponse("198.51.100.10", 40001))

	want := []bool{true, true, false}
	if len(changes) != len(want) {
		t.Fatalf("got %d callbacks, want %d", len(changes), len(want))
	}
	for i := range want {
		if changes[i] != want[i] {
			t.Errorf("callback %d changed = %t, want %t", i, changes[i], want[i])
		}
	}
}

func stunResponse(ip string, port int) []byte {
	packet := make([]byte, 32)
	binary.BigEndian.PutUint16(packet[0:2], BindingResponse)
	binary.BigEndian.PutUint32(packet[4:8], MagicCookie)
	binary.BigEndian.PutUint16(packet[20:22], XorMappedAddress)
	binary.BigEndian.PutUint16(packet[22:24], 8)
	packet[25] = 0x01

	cookie := packet[4:8]
	binary.BigEndian.PutUint16(packet[26:28], uint16(port)^uint16(MagicCookie>>16))
	address := net.ParseIP(ip).To4()
	for i := range address {
		packet[28+i] = address[i] ^ cookie[i]
	}
	return packet
}
