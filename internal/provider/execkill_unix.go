//go:build !windows

package provider

import (
	"os/exec"
	"syscall"
)

// configureProcessGroup puts the child in its own process group so the whole
// group — the CLI's launcher shim and every worker it spawns — can be killed
// as a unit on cancellation.
func configureProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killProcessTree signals the child's whole process group. Without this,
// exec.CommandContext's default cancellation kills only the tracked PID and
// can orphan a worker that keeps running with unrestricted permissions after
// Starshp has already reported the run stopped.
func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	// Negative PID addresses the process group established by Setpgid above.
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
