//go:build !windows

package delegate

import (
	"os/exec"
	"syscall"
	"time"
)

// prepareTree puts the child in its own process group so killTree can stop
// everything it started.
func prepareTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killTree sends SIGTERM to the child's process group, then SIGKILL if it is
// still there five seconds later.
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	pgid := -cmd.Process.Pid
	if err := syscall.Kill(pgid, syscall.SIGTERM); err != nil {
		return cmd.Process.Kill()
	}
	go func() {
		time.Sleep(5 * time.Second)
		_ = syscall.Kill(pgid, syscall.SIGKILL)
	}()
	return nil
}
