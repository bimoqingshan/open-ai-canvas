//go:build !unix

package runtime

import (
	"os"
	"os/exec"
)

// Unknown process liveness is treated as active; do not reclaim another owner's directory.
func runtimeProcessAlive(int) bool                 { return true }
func directoryOwnedByCurrentUser(os.FileInfo) bool { return true }
func configureRuntimeProcessGroup(*exec.Cmd)       {}
func killRuntimeProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
