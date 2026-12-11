//go:build !unix

package httpd

import (
	"os"
	"os/exec"
)

// 此平台没有进程组信号：停止只结束直接子进程。
func configureShellProcess(*exec.Cmd) {}

func terminateShellGroup(command *exec.Cmd) error { return killShellGroup(command) }

func killShellGroup(command *exec.Cmd) error {
	if command.Process == nil {
		return os.ErrProcessDone
	}
	return command.Process.Kill()
}
