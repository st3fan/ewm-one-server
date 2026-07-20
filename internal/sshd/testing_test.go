package sshd

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/st3fan/ewm-one-server/internal/emulator"
)

// fakeEmulator stands in for `ewm one --tty`: it upper-cases what it
// reads, which is enough to prove the wiring without an emulator binary
// anywhere on the machine. It also records how it was treated, so tests
// can assert on the lifecycle.
type fakeEmulator struct {
	started    chan struct{}
	terminated atomic.Int32
	machines   atomic.Int32

	mu      sync.Mutex
	current *fakeMachine
}

func newFakeEmulator() *fakeEmulator {
	return &fakeEmulator{started: make(chan struct{}, 1)}
}

func (f *fakeEmulator) Start(ctx context.Context, stdin io.Reader, stdout io.Writer) (emulator.Machine, error) {
	m := &fakeMachine{owner: f, done: make(chan struct{}), stop: make(chan struct{})}
	f.machines.Add(1)
	f.mu.Lock()
	f.current = m
	f.mu.Unlock()

	go m.run(stdin, stdout)
	select {
	case f.started <- struct{}{}:
	default:
	}
	return m, nil
}

// waitStarted blocks until a machine has been started.
func (f *fakeEmulator) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-f.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no machine was started")
	}
}

type fakeMachine struct {
	owner *fakeEmulator
	done  chan struct{}
	stop  chan struct{}
	once  sync.Once
	code  int
}

func (m *fakeMachine) run(stdin io.Reader, stdout io.Writer) {
	defer close(m.done)
	buf := make([]byte, 256)
	for {
		select {
		case <-m.stop:
			return
		default:
		}
		n, err := stdin.Read(buf)
		if n > 0 {
			// Byte-wise ASCII, not bytes.ToUpper: that one is UTF-8
			// aware and would rewrite high bytes (0xff -> 0xef), which
			// is exactly the corruption the transparency test hunts.
			// The real emulator upper-cases a-z the same way.
			out := make([]byte, n)
			for i, c := range buf[:n] {
				if c >= 'a' && c <= 'z' {
					c -= 'a' - 'A'
				}
				out[i] = c
			}
			if _, werr := stdout.Write(out); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (m *fakeMachine) Wait() int {
	<-m.done
	return m.code
}

func (m *fakeMachine) Terminate() {
	m.once.Do(func() {
		m.owner.terminated.Add(1)
		close(m.stop)
	})
}

// testServer starts a server on a loopback port with a fake emulator and
// returns it plus the address to dial.
func testServer(t *testing.T, emu emulator.Emulator) (*Server, string) {
	t.Helper()

	hostKey, err := LoadOrGenerateHostKey(filepath.Join(t.TempDir(), "hostkey"))
	if err != nil {
		t.Fatalf("host key: %v", err)
	}

	server, err := New(Config{
		Addr:     "127.0.0.1:0",
		HostKey:  hostKey,
		Emulator: emu,
		Log:      slog.New(slog.DiscardHandler),
	})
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

	return server, server.Addr().String()
}

// dial connects as a client would, with any username and no credentials.
func dial(t *testing.T, addr, user string) *ssh.Client {
	t.Helper()
	client, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            user,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dialing %s: %v", addr, err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}
