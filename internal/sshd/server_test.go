package sshd

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// TestAnyUserConnectsWithoutCredentials is the headline property: no
// password, no key, any username.
func TestAnyUserConnectsWithoutCredentials(t *testing.T) {
	_, addr := testServer(t, newFakeEmulator())

	for _, user := range []string{"woz", "root", "", "someone-else"} {
		client := dial(t, addr, user)
		session, err := client.NewSession()
		if err != nil {
			t.Fatalf("user %q: NewSession: %v", user, err)
		}
		session.Close()
	}
}

// TestSessionCarriesBytesBothWays proves the channel really is the
// machine's keyboard and display.
func TestSessionCarriesBytesBothWays(t *testing.T) {
	emu := newFakeEmulator()
	_, addr := testServer(t, emu)

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer session.Close()

	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	if _, err := io.WriteString(stdin, "e000.e003\r"); err != nil {
		t.Fatalf("writing to session: %v", err)
	}

	got := readAtLeast(t, stdout, len("e000.e003\r"))
	if want := "E000.E003\r"; !strings.Contains(got, want) {
		t.Errorf("read %q, want it to contain %q", got, want)
	}
}

// TestSessionIsByteTransparent pins that nothing in the path rewrites
// the stream. The Apple 1's display bytes are 7-bit and its input
// includes raw control codes (Ctrl-A..Ctrl-Z reach the machine, and ESC
// is the monitor's cancel-line key), so any helpful translation here
// would corrupt a real session.
func TestSessionIsByteTransparent(t *testing.T) {
	emu := newFakeEmulator()
	_, addr := testServer(t, emu)

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer session.Close()

	stdin, _ := session.StdinPipe()
	stdout, _ := session.StdoutPipe()
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	// ESC, Ctrl-A, CR, NUL, and a high byte.
	payload := []byte{0x1b, 0x01, 0x0d, 0x00, 0xff}
	if _, err := stdin.Write(payload); err != nil {
		t.Fatalf("writing to session: %v", err)
	}

	buf := make([]byte, len(payload))
	if err := readFull(t, stdout, buf); err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Errorf("read % x, want % x — something in the path is not byte-transparent", buf, payload)
	}
}

// TestPTYRequestIsAcknowledged pins the counter-intuitive reply.
//
// We allocate no pty, because `ewm one --tty` does no terminal control.
// But the OpenSSH client only puts its own terminal into raw mode when
// the server acks pty-req, and without raw mode the user gets line
// buffering and local echo — which the Woz Monitor cannot work with.
// "Fixing" this to an honest refusal silently regresses every session.
func TestPTYRequestIsAcknowledged(t *testing.T) {
	_, addr := testServer(t, newFakeEmulator())

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer session.Close()

	if err := session.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err != nil {
		t.Fatalf("RequestPty was refused (%v) — clients will stay in cooked mode with local echo", err)
	}
}

// TestSessionWorksWithoutAPTY covers the scripted/nc-style caller.
func TestSessionWorksWithoutAPTY(t *testing.T) {
	emu := newFakeEmulator()
	_, addr := testServer(t, emu)

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer session.Close()

	stdin, _ := session.StdinPipe()
	stdout, _ := session.StdoutPipe()
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	io.WriteString(stdin, "hi\r")
	if got := readAtLeast(t, stdout, 3); !strings.Contains(got, "HI") {
		t.Errorf("read %q, want it to contain %q", got, "HI")
	}
}

// TestExecAndSubsystemAreRefused: this server runs one program.
//
// Each subtest dials its own connection, both because that is what a
// real `ssh host id` or `sftp host` does, and because a shared one would
// let the connection's single session slot refuse the second request —
// passing for the wrong reason.
func TestExecAndSubsystemAreRefused(t *testing.T) {
	emu := newFakeEmulator()
	_, addr := testServer(t, emu)

	t.Run("exec", func(t *testing.T) {
		session, err := dial(t, addr, "woz").NewSession()
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		defer session.Close()
		if err := session.Run("id"); err == nil {
			t.Error("exec succeeded, want it refused")
		}
	})

	t.Run("subsystem", func(t *testing.T) {
		session, err := dial(t, addr, "woz").NewSession()
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		defer session.Close()
		if err := session.RequestSubsystem("sftp"); err == nil {
			t.Error("subsystem succeeded, want it refused")
		}
	})

	if n := emu.machines.Load(); n != 0 {
		t.Errorf("started %d machines for refused requests, want 0", n)
	}
}

// TestPortForwardingIsRefused: no tunneling through the museum.
func TestPortForwardingIsRefused(t *testing.T) {
	_, addr := testServer(t, newFakeEmulator())
	client := dial(t, addr, "woz")

	if conn, err := client.Dial("tcp", "127.0.0.1:1"); err == nil {
		conn.Close()
		t.Error("direct-tcpip succeeded, want it refused")
	}
}

// TestOneMachinePerConnection: a second session channel is refused
// rather than quietly starting a second 1 MHz loop.
func TestOneMachinePerConnection(t *testing.T) {
	emu := newFakeEmulator()
	_, addr := testServer(t, emu)
	client := dial(t, addr, "woz")

	first, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer first.Close()
	if err := first.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	if second, err := client.NewSession(); err == nil {
		second.Close()
		t.Error("a second session channel was accepted, want one machine per connection")
	}
}

// readAtLeast reads until it has n bytes or the deadline passes.
func readAtLeast(t *testing.T, r io.Reader, n int) string {
	t.Helper()
	var got []byte
	deadline := time.Now().Add(5 * time.Second)
	for len(got) < n && time.Now().Before(deadline) {
		buf := make([]byte, 256)
		read, err := r.Read(buf)
		got = append(got, buf[:read]...)
		if err != nil {
			break
		}
	}
	if len(got) < n {
		t.Fatalf("read only %q (%d bytes), want at least %d", got, len(got), n)
	}
	return string(got)
}

func readFull(t *testing.T, r io.Reader, buf []byte) error {
	t.Helper()
	type result struct{ err error }
	ch := make(chan result, 1)
	go func() {
		_, err := io.ReadFull(r, buf)
		ch <- result{err}
	}()
	select {
	case res := <-ch:
		return res.err
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reading from session")
		return nil
	}
}
