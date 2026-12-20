//go:build !unix

package runtime

import (
	"os"
	"os/exec"
	"time"
)

func waitChildAfterEOF(waitDone <-chan error, _ time.Duration, _, kill func()) error {
	kill()
	return <-waitDone
}

// Unknown process liveness is treated as active; do not reclaim another owner's directory.
func runtimeProcessAlive(int) bool                 { return true }
func directoryOwnedByCurrentUser(os.FileInfo) bool { return true }
func openMarkerNoFollow(path string) (*os.File, error) {
	return os.Open(path)
}
func configureRuntimeProcessGroup(*exec.Cmd)       {}
func terminateRuntimeProcessGroupByPID(int) error  { return nil }
func killRuntimeProcessGroupByPID(int) error       { return nil }
func terminateRuntimeProcessGroup(*exec.Cmd) error { return nil }
func killRuntimeProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
