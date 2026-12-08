package team

import "strings"

// sessionRecreationNeeded 报告会话已确定无法恢复（被后端清理、血缘损坏）：
// 工作线据此换一个新会话并补交接包（executeDispatch）。
func sessionRecreationNeeded(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	// zcode-acp-server 的 sessionEvicted（占位映射仍在、后端会话已被清理，zh/en 两种
	// 文案）与血缘链损坏同属确定无法恢复；通用的 "Internal error" 不在此列。
	return strings.Contains(text, "session not found") || strings.Contains(text, "session_not_found") ||
		strings.Contains(text, "会话不存在") || strings.Contains(text, "找不到会话") ||
		strings.Contains(text, "已被后端清理") || strings.Contains(text, "no longer exists in the backend") ||
		strings.Contains(text, "project.session-lineage-invalid")
}
