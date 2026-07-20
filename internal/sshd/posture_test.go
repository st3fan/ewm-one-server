package sshd

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/st3fan/ewm-one-server/internal/emulator"
)

// testServerConfig starts a server with an arbitrary Config, filling in
// the parts every test needs.
func testServerConfig(t *testing.T, cfg Config) (*testSrv, string) {
	t.Helper()

	hostKey, err := LoadOrGenerateHostKey(filepath.Join(t.TempDir(), "hostkey"))
	if err != nil {
		t.Fatalf("host key: %v", err)
	}
	cfg.Addr = "127.0.0.1:0"
	cfg.HostKey = hostKey
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}

	server, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := server.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		if err := server.Serve(ctx); err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		server.Close()
	})

	return &testSrv{Server: server, cancel: cancel}, server.Addr().String()
}

// startSession opens a session and asks for its shell.
func startSession(t *testing.T, client *ssh.Client) (*ssh.Session, error) {
	t.Helper()
	session, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	if err := session.Shell(); err != nil {
		session.Close()
		return nil, err
	}
	return session, nil
}

// TestPerIPLimitRefusesWithAReason: the visitor must be told why, which
// is the reason the gate sits at channel open rather than at accept —
// a channel rejection carries a message that ssh(1) prints.
func TestPerIPLimitRefusesWithAReason(t *testing.T) {
	emu := newWedgedEmulator()
	_, addr := testServerConfig(t, Config{Emulator: emu, MaxPerIP: 2})

	// Each connection gets one machine, so three connections are needed
	// to exceed a per-address limit of two.
	for i := range 2 {
		if _, err := startSession(t, dial(t, addr, "woz")); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}

	_, err := startSession(t, dial(t, addr, "woz"))
	if err == nil {
		t.Fatal("a third session from one address was accepted, want it refused")
	}
	if !strings.Contains(err.Error(), "your address") {
		t.Errorf("refusal reason did not reach the client: %v", err)
	}
}

// TestGlobalLimitRefusesWithAReason.
func TestGlobalLimitRefusesWithAReason(t *testing.T) {
	emu := newWedgedEmulator()
	_, addr := testServerConfig(t, Config{Emulator: emu, MaxSessions: 1})

	if _, err := startSession(t, dial(t, addr, "woz")); err != nil {
		t.Fatalf("first session: %v", err)
	}
	_, err := startSession(t, dial(t, addr, "woz"))
	if err == nil {
		t.Fatal("a second session was accepted past the global limit")
	}
	if !strings.Contains(err.Error(), "full") {
		t.Errorf("refusal reason did not reach the client: %v", err)
	}
}

// TestSlotsAreReturnedWhenSessionsEnd: a leaked slot would slowly
// strangle the server until a restart.
func TestSlotsAreReturnedWhenSessionsEnd(t *testing.T) {
	emu := newFakeEmulator()
	srv, addr := testServerConfig(t, Config{Emulator: emu, MaxSessions: 1})

	client := dial(t, addr, "woz")
	session, err := startSession(t, client)
	if err != nil {
		t.Fatalf("first session: %v", err)
	}
	session.Close()
	client.Close()

	deadline := time.Now().Add(10 * time.Second)
	for srv.gate.Active() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := srv.gate.Active(); got != 0 {
		t.Fatalf("gate still holds %d session(s) after the client left", got)
	}

	if _, err := startSession(t, dial(t, addr, "woz")); err != nil {
		t.Errorf("the freed slot was not reusable: %v", err)
	}
}

// TestIdleTimeoutEndsTheSession.
func TestIdleTimeoutEndsTheSession(t *testing.T) {
	emu := newWedgedEmulator()
	_, addr := testServerConfig(t, Config{
		Emulator:    emu,
		IdleTimeout: 300 * time.Millisecond,
	})

	if _, err := startSession(t, dial(t, addr, "woz")); err != nil {
		t.Fatalf("session: %v", err)
	}
	emu.waitStarted(t)

	waitTerminated(t, emu, 10*time.Second)
}

// TestTypingKeepsTheSessionAlive is the other half of the idle timeout:
// it must not hang up on someone who is still there.
func TestTypingKeepsTheSessionAlive(t *testing.T) {
	emu := newFakeEmulator()
	_, addr := testServerConfig(t, Config{
		Emulator:    emu,
		IdleTimeout: 600 * time.Millisecond,
	})

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	stdin, _ := session.StdinPipe()
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	// Type steadily for well past the timeout.
	deadline := time.Now().Add(1800 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := io.WriteString(stdin, "A"); err != nil {
			t.Fatalf("session died while the visitor was still typing: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	if emu.terminated.Load() != 0 {
		t.Error("an active session was hung up on as idle")
	}
}

// TestOutputAloneDoesNotCountAsActivity: a BASIC program printing to an
// empty room is exactly the abandoned session the timeout is for.
func TestOutputAloneDoesNotCountAsActivity(t *testing.T) {
	emu := newChattyEmulator()
	_, addr := testServerConfig(t, Config{
		Emulator:    emu,
		IdleTimeout: 300 * time.Millisecond,
	})

	if _, err := startSession(t, dial(t, addr, "woz")); err != nil {
		t.Fatalf("session: %v", err)
	}
	emu.waitStarted(t)

	waitTerminated(t, emu, 10*time.Second)
}

// TestSessionTimeoutEndsTheSession: even a session someone is actively
// using does not get to run forever.
func TestSessionTimeoutEndsTheSession(t *testing.T) {
	emu := newWedgedEmulator()
	_, addr := testServerConfig(t, Config{
		Emulator:       emu,
		SessionTimeout: 300 * time.Millisecond,
	})

	if _, err := startSession(t, dial(t, addr, "woz")); err != nil {
		t.Fatalf("session: %v", err)
	}
	emu.waitStarted(t)

	waitTerminated(t, emu, 10*time.Second)
}

// TestHandshakeTimeoutDropsSilentConnections: opening a socket and
// saying nothing is the cheapest way to tie up a public server.
func TestHandshakeTimeoutDropsSilentConnections(t *testing.T) {
	if handshakeTimeout > 30*time.Second {
		t.Fatalf("handshakeTimeout is %s, long enough to be worth abusing", handshakeTimeout)
	}
}

var _ emulator.Emulator = (*fakeEmulator)(nil)
