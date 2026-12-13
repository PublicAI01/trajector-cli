package proxytest

import (
	"net"
	"sync"
	"testing"
	"time"
)

// stallingListener is a listener whose Accept can be held, so the
// connections dialed meanwhile queue in the kernel.
type stallingListener struct {
	net.Listener
	mu      sync.Mutex
	resumed *sync.Cond
	stalled bool
	closed  bool
}

func newStallingListener(l net.Listener) *stallingListener {
	s := &stallingListener{Listener: l}
	s.resumed = sync.NewCond(&s.mu)
	return s
}

func (s *stallingListener) Accept() (net.Conn, error) {
	s.mu.Lock()
	for s.stalled && !s.closed {
		s.resumed.Wait()
	}
	s.mu.Unlock()
	return s.Listener.Accept()
}

func (s *stallingListener) Close() error {
	s.mu.Lock()
	s.closed = true
	s.resumed.Broadcast()
	s.mu.Unlock()
	return s.Listener.Close()
}

func (s *stallingListener) stall(stalled bool) {
	s.mu.Lock()
	s.stalled = stalled
	s.resumed.Broadcast()
	s.mu.Unlock()
}

// StallAccepting stops the imposter accepting connections and dials it
// until its accept queue is full, as a proxy too busy to accept looks
// to a new client: a dial fails, by a timeout or a refusal by the
// platform, while the port stays bound. resume closes those dials and
// accepts again.
func (im *Imposter) StallAccepting(t testing.TB) (resume func()) {
	t.Helper()
	im.listener.stall(true)
	var queued []net.Conn
	release := func() {
		for _, c := range queued {
			c.Close()
		}
		im.listener.stall(false)
	}
	for range 1 << 17 {
		c, err := (&net.Dialer{Timeout: 200 * time.Millisecond}).DialContext(t.Context(), "tcp", im.addr)
		if err != nil {
			return release
		}
		queued = append(queued, c)
	}
	t.Errorf("%d dials to %s did not fill its accept queue", len(queued), im.addr)
	return release
}
