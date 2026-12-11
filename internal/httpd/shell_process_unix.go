//go:build unix

package httpd

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// 独立进程组让停止覆盖命令自己派生的子进程，而不只是启动它的 shell。
func configureShellProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func terminateShellGroup(command *exec.Cmd) error { return signalShellGroup(command, syscall.SIGTERM) }

func killShellGroup(command *exec.Cmd) error { return signalShellGroup(command, syscall.SIGKILL) }

func signalShellGroup(command *exec.Cmd, signal syscall.Signal) error {
	if command.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-command.Process.Pid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
