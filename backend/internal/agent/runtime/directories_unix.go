//go:build unix

package runtime

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

func runtimeProcessAlive(pid int) bool {
	if pid <= 0 {
		return true
	}
	return syscall.Kill(pid, 0) != syscall.ESRCH
}

func directoryOwnedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func openMarkerNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

func configureRuntimeProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return terminateRuntimeProcessGroup(cmd)
	}
}

func waitChildAfterEOF(waitDone <-chan error, grace time.Duration, terminate, kill func()) error {
	timer := time.NewTimer(grace)
	select {
	case err := <-waitDone:
		timer.Stop()
		return err
	case <-timer.C:
		terminate()
		killTimer := time.NewTimer(grace)
		select {
		case err := <-waitDone:
			killTimer.Stop()
			return err
		case <-killTimer.C:
			kill()
			return <-waitDone
		}
	}
}

func terminateRuntimeProcessGroupByPID(pgid int) error {
	if pgid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pgid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

func killRuntimeProcessGroupByPID(pgid int) error {
	if pgid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

func terminateRuntimeProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	if err := terminateRuntimeProcessGroupByPID(cmd.Process.Pid); err != nil {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	return nil
}

func killRuntimeProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	if err := killRuntimeProcessGroupByPID(cmd.Process.Pid); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
