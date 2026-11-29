package device

import (
	"net"
	"runtime"
	"syscall"
	"testing"
)

func TestIsTransientReceiveError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "connection reset", err: syscall.ECONNRESET, want: true},
		{name: "connection refused", err: syscall.ECONNREFUSED, want: true},
		{name: "closed socket", err: net.ErrClosed, want: false},
	}
	if runtime.GOOS == "windows" {
		tests = append(tests,
			struct {
				name string
				err  error
				want bool
			}{name: "Windows UDP reset", err: syscall.Errno(10054), want: true},
			struct {
				name string
				err  error
				want bool
			}{name: "Windows UDP refused", err: syscall.Errno(10061), want: true},
		)
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isTransientReceiveError(test.err); got != test.want {
				t.Fatalf("isTransientReceiveError(%v) = %v, want %v", test.err, got, test.want)
			}
		})
	}
}
