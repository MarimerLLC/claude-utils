package delegate

import (
	"os/exec"
	"strconv"

	"github.com/MarimerLLC/claude-utils/internal/proc"
)

func prepareTree(cmd *exec.Cmd) {}

// killTree stops the child and everything it started. Process.Kill alone
// would leave grandchildren (a shell's dotnet test, wsl.exe's session) running.
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	tk := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	proc.HideWindow(tk)
	if err := tk.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
