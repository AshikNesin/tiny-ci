//go:build unix

package agent

import (
	"os/exec"
	"syscall"
)

// detach starts cmd in its own session, so it outlives the shell that
// started this process.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// processAlive reports whether pid exists.
func processAlive(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == nil }
