package emulator

import (
	"cmp"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"time"
)

// Emulator starts one machine bound to a session's streams. The
// interface exists so the SSH server can be tested end to end without an
// emulator binary anywhere on the machine.
type Emulator interface {
	Start(ctx context.Context, stdin io.Reader, stdout io.Writer) (Machine, error)
}

// Machine is one running emulator, from the server's point of view.
type Machine interface {
	// Wait blocks until the machine exits and reports its exit code.
	Wait() int
	// Terminate ends the machine and everything it spawned. It is safe
	// to call more than once and from more than one goroutine — every
	// way a session can end funnels through it.
	Terminate()
}

// Process is the real Emulator: it runs the operator's -command.
type Process struct {
	// Args is the parsed command line, argv[0] already resolved.
	Args []string
	// Log receives the emulator's stderr, which must never reach the
	// session — diagnostics in the display stream would look like the
	// machine had gone mad.
	Log *slog.Logger
	// Grace is how long a machine gets between SIGTERM and SIGKILL.
	// Zero means DefaultGrace.
	Grace time.Duration
}

// Start launches the emulator with the session's streams as its
// keyboard and display. No pty is involved: `ewm one --tty` does no
// terminal control, so plain pipes carry the bytes unchanged.
func (p *Process) Start(ctx context.Context, stdin io.Reader, stdout io.Writer) (Machine, error) {
	cmd := exec.Command(p.Args[0], p.Args[1:]...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = &logWriter{log: p.Log}

	// os/exec runs the stream copying in goroutines, and the one reading
	// from the SSH channel does not unblock just because the process
	// died. WaitDelay is what stops Wait from hanging on it forever.
	cmd.WaitDelay = 5 * time.Second

	// Its own process group, so Terminate reaches anything it spawns.
	setProcessGroup(cmd)

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return newProcessMachine(cmd, cmp.Or(p.Grace, DefaultGrace), p.Log), nil
}

// logWriter turns the emulator's stderr into server log lines.
type logWriter struct {
	log *slog.Logger
}

func (w *logWriter) Write(b []byte) (int, error) {
	w.log.Warn("emulator stderr", "message", string(b))
	return len(b), nil
}
