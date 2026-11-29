//go:build !unix && !windows

package acpagents

// Unknown process state preserves the native running indication.
func agentProcessGone(pid int32) bool { return false }
