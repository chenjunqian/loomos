//go:build !unix

package procmgr

import (
	"os"
	"os/exec"
)

func setProcessGroup(cmd *exec.Cmd, detach bool) {}

func terminateProcessGroup(pid int, kill bool) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}
