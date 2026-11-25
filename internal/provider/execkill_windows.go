//go:build windows

package provider

import (
	"os/exec"
	"strconv"
)

// configureProcessGroup is a no-op on Windows: taskkill /T discovers the whole
// tree from the parent PID on its own, so no creation flags are needed, and
// CREATE_NEW_PROCESS_GROUP would only change console-signal delivery.
func configureProcessGroup(cmd *exec.Cmd) {}

// killProcessTree terminates cmd's process and every descendant.
//
// exec.CommandContext's default cancellation kills only the single tracked
// PID. On Windows claude/codex are launcher shims (typically around a Node
// runtime), so killing the shim can orphan the real worker — which keeps
// running with unrestricted file-system and shell access after Starshp has
// already reported the run stopped. taskkill /T /F walks the tree.
func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run(); err != nil {
		// taskkill also fails when the tree already exited; fall back to the
		// direct child so cancellation never silently does nothing. A
		// "process already finished" error here is reported as such to
		// os/exec, which treats it as a successful cancellation.
		return cmd.Process.Kill()
	}
	return nil
}
