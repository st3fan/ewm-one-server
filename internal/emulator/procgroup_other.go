//go:build !unix

package emulator

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcessGroup is a no-op off Unix: there are no process groups to
// join. The server is meant for Unix hosts; this keeps other platforms
// compiling rather than pretending to offer the same guarantees.
func setProcessGroup(*exec.Cmd) {}

// signalGroup falls back to killing the single process. A wrapper
// script's children can survive this.
func signalGroup(pid int, _ syscall.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
