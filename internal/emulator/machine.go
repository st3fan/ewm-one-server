package emulator

import (
	"errors"
	"log/slog"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// DefaultGrace is how long a machine gets between SIGTERM and SIGKILL.
// The emulator has nothing to flush, so this is short — it exists so a
// wrapper script can tidy up, not so anyone can save their work.
const DefaultGrace = 2 * time.Second

// processMachine supervises one running emulator process.
type processMachine struct {
	cmd   *exec.Cmd
	log   *slog.Logger
	grace time.Duration
	once  sync.Once

	done chan struct{} // closed when Wait has the exit code
	code int
}

func newProcessMachine(cmd *exec.Cmd, grace time.Duration, log *slog.Logger) *processMachine {
	m := &processMachine{cmd: cmd, log: log, grace: grace, done: make(chan struct{})}
	go m.reap()
	return m
}

// reap waits for the process exactly once; Wait callers read the result.
func (m *processMachine) reap() {
	err := m.cmd.Wait()
	switch {
	case err == nil:
		m.code = 0
	case errors.Is(err, exec.ErrWaitDelay):
		// The process exited cleanly but a stream copier was still
		// blocked on the SSH channel. Not the machine's fault.
		m.code = 0
	default:
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			m.code = exitErr.ExitCode()
		} else {
			m.log.Error("waiting for emulator", "error", err)
			m.code = 1
		}
	}
	close(m.done)
}

// Wait blocks until the machine exits and reports its exit code.
func (m *processMachine) Wait() int {
	<-m.done
	return m.code
}

// Terminate ends the machine and everything it spawned, and returns once
// it is gone (or once SIGKILL has been sent).
//
// This is the single funnel every ending goes through — clean hangup,
// abrupt drop, silent drop, timeout, server shutdown — so there is
// exactly one piece of code that can leave a 1 MHz loop running.
// Repeated and concurrent calls are safe: later callers block until the
// first has finished, then return.
func (m *processMachine) Terminate() {
	m.once.Do(func() {
		if m.cmd.Process == nil {
			return
		}
		pid := m.cmd.Process.Pid

		// Ask nicely, so a wrapper script can run its traps.
		if err := signalGroup(pid, syscall.SIGTERM); err != nil {
			m.log.Debug("signalling emulator group", "signal", "TERM", "error", err)
		}
		select {
		case <-m.done:
			return
		case <-time.After(m.grace):
		}

		// Out of patience. SIGKILL cannot be caught or ignored, so this
		// is where the guarantee actually lives.
		m.log.Warn("emulator ignored SIGTERM, killing", "pid", pid, "grace", m.grace)
		if err := signalGroup(pid, syscall.SIGKILL); err != nil {
			m.log.Debug("signalling emulator group", "signal", "KILL", "error", err)
		}
	})
}
