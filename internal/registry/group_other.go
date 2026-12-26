//go:build !unix

package registry

import (
	"os/exec"
	"time"
)

// Without process groups only the process that was started is ended: what it
// started itself can stay behind.

func leadGroup(*exec.Cmd) {}

func endGroup(*exec.Cmd, time.Duration) {}

func killGroup(*exec.Cmd) {}
