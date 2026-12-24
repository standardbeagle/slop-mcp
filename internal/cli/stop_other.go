//go:build !unix

package cli

import "os/exec"

// stopWithChildren leaves the default: the end of the context kills the tool's
// first process, and WaitDelay bounds the wait for the rest.
func stopWithChildren(*exec.Cmd) {}
