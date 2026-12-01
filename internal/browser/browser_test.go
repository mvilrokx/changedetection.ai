package browser

import (
	"net"
	"testing"
	"time"

	"changedetection/internal/policy"
)

// unreachableAddr is a local address with nothing listening, so connecting fails at once.
func unreachableAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

func TestNewBrowserIsNotConnectedUntilItIsHealthy(t *testing.T) {
	b := New(t.Context(), unreachableAddr(t))

	if b.Healthy(t.Context()) {
		t.Error("Healthy = true on a browser that never connected")
	}
	if _, err := b.NewSession(t.Context(), policy.Site{Domain: "example.com"}); err == nil {
		t.Error("NewSession succeeded on a browser that never connected")
	}
	if err := b.WaitHealthy(t.Context(), 200*time.Millisecond); err == nil {
		t.Error("WaitHealthy succeeded with nothing listening")
	}
	// The failed session must not count as open, or a later recycle would refuse forever.
	if b.sessions != 0 {
		t.Errorf("sessions = %d after a failed NewSession, want 0", b.sessions)
	}
}
