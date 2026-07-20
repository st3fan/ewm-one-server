package emulator

import (
	"errors"
	"log/slog"
	"os/exec"
	"sync"
)

// processMachine supervises one running emulator process.
type processMachine struct {
	cmd  *exec.Cmd
	log  *slog.Logger
	once sync.Once

	done chan struct{} // closed when Wait has the exit code
	code int
}

func newProcessMachine(cmd *exec.Cmd, log *slog.Logger) *processMachine {
	m := &processMachine{cmd: cmd, log: log, done: make(chan struct{})}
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

// Terminate ends the machine. Safe to call repeatedly and concurrently.
func (m *processMachine) Terminate() {
	m.once.Do(func() {
		if m.cmd.Process == nil {
			return
		}
		if err := m.cmd.Process.Kill(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			m.log.Debug("killing emulator", "error", err)
		}
	})
}
