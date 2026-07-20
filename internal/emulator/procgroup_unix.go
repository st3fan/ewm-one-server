//go:build unix

package emulator

import (
	"os/exec"
	"syscall"
)

// setProcessGroup puts the emulator in its own process group so the
// whole group can be signalled later. This is what makes -command safe
// to point at a wrapper script: killing the script alone would leave the
// emulator it spawned running at 1 MHz with nobody attached.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup sends sig to the whole process group led by pid.
//
// Setpgid above guarantees the child's process group id equals its pid,
// which is what makes the negative-pid form safe here: without it, a
// negative pid could name some other group entirely.
func signalGroup(pid int, sig syscall.Signal) error {
	return syscall.Kill(-pid, sig)
}
