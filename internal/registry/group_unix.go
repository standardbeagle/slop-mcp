//go:build unix

package registry

import (
	"os/exec"
	"syscall"
	"time"
)

// leadGroup makes cmd, not yet started, the leader of a process group of its
// own. A daemon that a server starts to outlive it has a group or session of
// its own and is not in this one.
func leadGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup reports whether anyone was left in cmd's group to get sig. The
// group keeps its number while it has a member, also after its leader is gone.
func signalGroup(cmd *exec.Cmd, sig syscall.Signal) bool {
	if cmd.Process == nil || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		return false
	}
	return syscall.Kill(-cmd.Process.Pid, sig) == nil
}

// endGroup asks what is left of cmd's group to end, and kills it after grace.
func endGroup(cmd *exec.Cmd, grace time.Duration) {
	if !signalGroup(cmd, syscall.SIGTERM) {
		return
	}
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		if !signalGroup(cmd, 0) {
			return
		}
	}
	killGroup(cmd)
}

func killGroup(cmd *exec.Cmd) { signalGroup(cmd, syscall.SIGKILL) }
