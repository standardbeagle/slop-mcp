//go:build unix

package cli

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// stopWithChildren makes the end of cmd's context kill everything the tool
// started, not only its first process. The tool gets a process group of its
// own, so nothing else is in reach.
func stopWithChildren(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone // it exited by itself at the same moment
		}
		return err
	}
}
