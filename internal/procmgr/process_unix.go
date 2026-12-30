//go:build unix

package procmgr

import (
	"os/exec"
	"syscall"
)

func setProcessGroup(cmd *exec.Cmd, detach bool) {
	if detach {
		// Setsid makes the child a session and process-group leader with no
		// controlling terminal, so prompts that read /dev/tty fail instead of
		// blocking an unattended subprocess.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func terminateProcessGroup(pid int, kill bool) error {
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(-pid, sig)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}
