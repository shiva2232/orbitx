package peerendpoint

import "testing"

func TestParseFirebaseEvent(t *testing.T) {
	tests := []struct {
		name string
		data string
		want Endpoint
		ok   bool
	}{
		{
			name: "Firebase root event",
			data: `{"path":"/","data":{"publicIp":"198.51.100.10","publicPort":42000,"wireguardPublicKey":"peer-key"}}`,
			want: Endpoint{PublicIP: "198.51.100.10", PublicPort: 42000, PublicKey: "peer-key"},
			ok:   true,
		},
		{
			name: "direct endpoint event",
			data: `{"publicIp":"198.51.100.11","publicPort":42001,"wireguardPublicKey":"peer-key"}`,
			want: Endpoint{PublicIP: "198.51.100.11", PublicPort: 42001, PublicKey: "peer-key"},
			ok:   true,
		},
		{
			name: "endpoint not yet published",
			data: `{"path":"/","data":null}`,
		},
		{
			name: "invalid port",
			data: `{"publicIp":"198.51.100.10","publicPort":70000,"wireguardPublicKey":"peer-key"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok, err := ApplyFirebaseEvent([]byte(test.data), Endpoint{})
			if err != nil {
				t.Fatalf("ParseFirebaseEvent returned error: %v", err)
			}
			if ok != test.ok {
				t.Fatalf("ParseFirebaseEvent ok = %v, want %v", ok, test.ok)
			}
			if got != test.want {
				t.Fatalf("ParseFirebaseEvent = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestEndpointChangeDetectionDuringRetry(t *testing.T) {
	current := Endpoint{PublicIP: "198.51.100.10", PublicPort: 42000, PublicKey: "peer-key"}

	updated, ok, err := ApplyFirebaseEvent([]byte(
		`{"path":"/","data":{"publicIp":"203.0.113.25","publicPort":53000,"wireguardPublicKey":"peer-key","updatedAt":123}}`,
	), current)
	if err != nil {
		t.Fatalf("ParseFirebaseEvent returned error: %v", err)
	}
	if !ok {
		t.Fatal("updated Firebase endpoint was ignored")
	}
	if !updated.ChangedFrom(current) {
		t.Fatal("changed IP and port did not trigger a peer endpoint update")
	}
	if updated.PublicIP != "203.0.113.25" || updated.PublicPort != 53000 {
		t.Fatalf("parsed endpoint = %#v, want updated IP and port", updated)
	}

	duplicate, ok, err := ApplyFirebaseEvent([]byte(
		`{"publicIp":"203.0.113.25","publicPort":53000,"wireguardPublicKey":"peer-key","updatedAt":456}`,
	), updated)
	if err != nil {
		t.Fatalf("ParseFirebaseEvent returned error: %v", err)
	}
	if !ok {
		t.Fatal("duplicate Firebase endpoint was ignored")
	}
	if duplicate.ChangedFrom(updated) {
		t.Fatal("metadata-only Firebase update should not reconfigure the peer")
	}
}

func TestParseFirebaseEventRejectsMalformedJSON(t *testing.T) {
	if _, _, err := ApplyFirebaseEvent([]byte(`{"publicIp":`), Endpoint{}); err == nil {
		t.Fatal("expected malformed Firebase event to return an error")
	}
}

func TestApplyFirebaseLeafEventsToCurrentEndpoint(t *testing.T) {
	current := Endpoint{PublicIP: "198.51.100.10", PublicPort: 42000, PublicKey: "peer-key"}

	updated, ok, err := ApplyFirebaseEvent([]byte(`{"path":"/publicIp","data":"203.0.113.25"}`), current)
	if err != nil {
		t.Fatalf("ApplyFirebaseEvent returned error for IP update: %v", err)
	}
	if !ok {
		t.Fatal("Firebase leaf IP update did not produce an endpoint")
	}
	if updated.PublicIP != "203.0.113.25" || updated.PublicPort != current.PublicPort ||
		updated.PublicKey != current.PublicKey {
		t.Fatalf("IP patch produced endpoint %#v", updated)
	}

	updated, ok, err = ApplyFirebaseEvent([]byte(`{"path":"/publicPort","data":53000}`), updated)
	if err != nil {
		t.Fatalf("ApplyFirebaseEvent returned error for port update: %v", err)
	}
	if !ok {
		t.Fatal("Firebase leaf port update did not produce an endpoint")
	}
	if updated.PublicIP != "203.0.113.25" || updated.PublicPort != 53000 ||
		updated.PublicKey != current.PublicKey {
		t.Fatalf("port patch produced endpoint %#v", updated)
	}
}
