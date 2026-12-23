//go:build !unix

package localhost

import "os/exec"

// setProcessGroup is a no-op: this platform has no process groups to put the command in.
func setProcessGroup(cmd *exec.Cmd) {}

// killProcessGroup stops the command alone.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
