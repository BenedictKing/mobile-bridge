//go:build unix

package acpagents

import "syscall"

func agentProcessGone(pid int32) bool {
	return syscall.Kill(int(pid), 0) == syscall.ESRCH
}
