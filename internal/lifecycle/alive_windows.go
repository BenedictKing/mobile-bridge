//go:build windows

package lifecycle

import "os"

// Windows 上 FindProcess 需要打开进程句柄，进程已退出时失败。
func processAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = process.Release()
	return true
}
