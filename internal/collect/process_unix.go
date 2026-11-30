//go:build darwin || linux

package collect

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// agy starts a language server: cancel its process group, not only the launcher.
func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
