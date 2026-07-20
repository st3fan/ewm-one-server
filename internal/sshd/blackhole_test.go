package sshd

import (
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// blackholeProxy forwards TCP between a client and the server until it
// is told to stop. After that it keeps both sockets open but delivers
// nothing in either direction — which is what a closed laptop lid, an
// expired NAT entry, or a pulled cable actually look like from the
// server's side. No error is ever reported; the connection simply goes
// quiet forever.
type blackholeProxy struct {
	listener net.Listener
	swallow  atomic.Bool
}

func newBlackholeProxy(t *testing.T, target string) *blackholeProxy {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	p := &blackholeProxy{listener: listener}
	t.Cleanup(func() { listener.Close() })

	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				client.Close()
				return
			}
			go p.pipe(client, server)
			go p.pipe(server, client)
		}
	}()
	return p
}

// pipe copies until the proxy starts swallowing, then holds the sockets
// open and discards everything.
func (p *blackholeProxy) pipe(dst io.Writer, src io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := src.Read(buf)
		if n > 0 && !p.swallow.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *blackholeProxy) addr() string { return p.listener.Addr().String() }

// blackhole starts swallowing traffic in both directions.
func (p *blackholeProxy) blackhole() { p.swallow.Store(true) }

// TestSilentDropTerminatesTheMachine is the guarantee that motivates the
// keepalive machinery at all.
//
// Nothing on a blackholed connection ever returns an error: conn.Wait
// never fires, reads never fail, writes disappear into the void. Without
// an active probe the emulator would keep running its 1 MHz loop for as
// long as the server lives, with nobody attached and nobody the wiser.
func TestSilentDropTerminatesTheMachine(t *testing.T) {
	// Compressed so the test finishes in seconds rather than the
	// minute-and-a-quarter the shipped values take.
	restore := shortenKeepalive(t, 200*time.Millisecond, 200*time.Millisecond, 2)
	defer restore()

	emu := newWedgedEmulator()
	_, addr := testServer(t, emu)

	proxy := newBlackholeProxy(t, addr)
	client := dial(t, proxy.addr(), "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	proxy.blackhole()

	waitTerminated(t, emu, 15*time.Second)
}

// shortenKeepalive compresses the keepalive timings for a test and
// returns the restore function.
func shortenKeepalive(t *testing.T, interval, timeout time.Duration, misses int) func() {
	t.Helper()
	oldInterval, oldTimeout, oldMisses := keepaliveInterval, keepaliveTimeout, keepaliveMisses
	keepaliveInterval, keepaliveTimeout, keepaliveMisses = interval, timeout, misses
	return func() {
		keepaliveInterval, keepaliveTimeout, keepaliveMisses = oldInterval, oldTimeout, oldMisses
	}
}
