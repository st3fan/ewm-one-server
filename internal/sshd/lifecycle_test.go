package sshd

import (
	"context"
	"net"
	"testing"
	"time"
)

// waitTerminated polls until the fake emulator reports a termination.
func waitTerminated(t *testing.T, emu *fakeEmulator, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if emu.terminated.Load() > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("machine was not terminated within %s — it would keep running with nobody attached", within)
}

// TestAbruptDropTerminatesTheMachine covers the client that dies without
// a goodbye: process killed, cable pulled at the socket level. The TCP
// connection resets, and conn.Wait is what notices.
//
// The emulator here is wedged on purpose. A well-behaved one exits when
// its input hits EOF, which would make this pass without ever proving
// that the server can end a session the emulator will not end itself.
func TestAbruptDropTerminatesTheMachine(t *testing.T) {
	emu := newWedgedEmulator()
	_, addr := testServer(t, emu)

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	// No Close on the session, no SSH disconnect message: just drop the
	// whole connection out from under the server.
	client.Close()

	waitTerminated(t, emu, 10*time.Second)
}

// TestServerShutdownTerminatesMachines: a restart must not leave the
// previous generation of emulators running.
func TestServerShutdownTerminatesMachines(t *testing.T) {
	emu := newWedgedEmulator()

	server, addr := testServerCtx(t, emu)

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	server.cancel() // the SIGTERM path

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if emu.terminated.Load() == 0 {
		t.Error("Shutdown returned with a machine still running")
	}
}

// TestShutdownStopsAcceptingConnections.
func TestShutdownStopsAcceptingConnections(t *testing.T) {
	server, addr := testServerCtx(t, newFakeEmulator())

	server.cancel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	if conn, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
		conn.Close()
		t.Error("the port still accepts connections after Shutdown")
	}
}

// TestSessionEndsWhenMachineExits: the emulator quitting on its own (the
// user typed the quit chord, or it crashed) must close the session
// rather than leave the client staring at a dead terminal.
func TestSessionEndsWhenMachineExits(t *testing.T) {
	emu := newFakeEmulator()
	_, addr := testServer(t, emu)

	client := dial(t, addr, "woz")
	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer session.Close()
	if err := session.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	emu.waitStarted(t)

	emu.mu.Lock()
	machine := emu.current
	emu.mu.Unlock()
	machine.Terminate() // as if the emulator exited by itself

	waited := make(chan error, 1)
	go func() { waited <- session.Wait() }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("session did not end after the machine exited")
	}
}
