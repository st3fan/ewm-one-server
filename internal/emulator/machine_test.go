//go:build unix

package emulator

import (
	"bytes"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// syncBuffer collects a process's output safely. os/exec writes it from
// a copier goroutine while the test reads it, and strings.Builder is not
// safe for that.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestTerminateKillsTheWholeProcessGroup is the guarantee that makes
// -command safe to point at a wrapper script: killing the script alone
// would leave the emulator it spawned running at 1 MHz with nobody
// attached.
func TestTerminateKillsTheWholeProcessGroup(t *testing.T) {
	var out syncBuffer
	p := &Process{
		Args: []string{"/bin/sh", "-c", "sleep 30 & echo $!; wait"},
		Log:  slog.New(slog.DiscardHandler),
	}
	machine, err := p.Start(t.Context(), strings.NewReader(""), &out)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// The shell prints its child's pid — the grandchild we must reap.
	var grandchild int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pid, err := strconv.Atoi(strings.TrimSpace(out.String())); err == nil {
			grandchild = pid
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if grandchild == 0 {
		t.Fatalf("never learned the grandchild pid (output %q)", out.String())
	}

	machine.Terminate()
	machine.Wait()

	if alive(grandchild) {
		syscall.Kill(grandchild, syscall.SIGKILL) // don't leak it from the test
		t.Errorf("grandchild %d survived Terminate: a wrapper script's emulator would be orphaned", grandchild)
	}
}

// TestTerminateIsIdempotent: every ending funnels through Terminate, and
// several of them can race (a hangup that coincides with a timeout).
func TestTerminateIsIdempotent(t *testing.T) {
	p := &Process{
		Args: []string{"/bin/sh", "-c", "sleep 30"},
		Log:  slog.New(slog.DiscardHandler),
	}
	machine, err := p.Start(t.Context(), strings.NewReader(""), &syncBuffer{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	done := make(chan struct{})
	for range 8 {
		go func() {
			machine.Terminate()
			done <- struct{}{}
		}()
	}
	for range 8 {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("concurrent Terminate calls deadlocked")
		}
	}
	machine.Wait()
}

// TestTerminateEscalatesToSIGKILL: a machine that ignores SIGTERM still
// dies. Without this the guarantee would rest on the emulator's good
// behaviour rather than on the server.
func TestTerminateEscalatesToSIGKILL(t *testing.T) {
	p := &Process{
		// trap '' TERM makes SIGTERM unreachable, as a wedged process
		// would.
		Args:  []string{"/bin/sh", "-c", "trap '' TERM; sleep 30"},
		Log:   slog.New(slog.DiscardHandler),
		Grace: 200 * time.Millisecond,
	}
	machine, err := p.Start(t.Context(), strings.NewReader(""), &syncBuffer{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	terminated := make(chan struct{})
	go func() {
		machine.Terminate()
		machine.Wait()
		close(terminated)
	}()

	select {
	case <-terminated:
	case <-time.After(10 * time.Second):
		t.Fatal("a process ignoring SIGTERM was never killed")
	}
}

// TestWaitReportsExitCode keeps `ssh host; echo $?` meaningful.
func TestWaitReportsExitCode(t *testing.T) {
	p := &Process{
		Args: []string{"/bin/sh", "-c", "exit 42"},
		Log:  slog.New(slog.DiscardHandler),
	}
	machine, err := p.Start(t.Context(), strings.NewReader(""), &syncBuffer{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if code := machine.Wait(); code != 42 {
		t.Errorf("Wait() = %d, want 42", code)
	}
}

// alive reports whether pid still exists (signal 0 probes without
// sending anything).
func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
