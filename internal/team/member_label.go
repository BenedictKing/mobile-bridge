package team

import "strings"

// agentLabels 与 web/i18n.js 的 AGENT_LABELS 保持一致；未知 Agent 回落 kind。
var agentLabels = map[string]string{
	"codex": "Codex", "kimi": "Kimi", "mcode": "MiniMax", "claude": "Claude", "dsh": "DeepSeek",
	"zcode": "ZCode", "opencode": "OpenCode", "workbuddy": "CodeBuddy",
	"acpagent": "ACP Agent", "acpagent-review": "ACP Agent Review",
}

// AgentLabel 返回 Agent 的展示名。
func AgentLabel(kind string) string {
	if label, ok := agentLabels[kind]; ok {
		return label
	}
	return kind
}

// ShortModel 把模型 id 收成末段（`account:…\GLM-5.3-Flash` → `GLM-5.3-Flash`，
// `kimi-code/k3.1-pro` → `k3.1-pro`），供展示名使用；与 web/team.js 同口径。
func ShortModel(model string) string {
	model = strings.TrimSpace(model)
	if index := strings.LastIndexAny(model, `/\`); index >= 0 {
		model = model[index+1:]
	}
	return model
}

// Label 是成员（能力档）的展示名：Agent · 模型 · 强度，由配置自动派生，
// 换模型/强度后随之更新。旧数据里的 Name（备注名）不再参与展示。
func (m *TeamMember) Label() string {
	if m == nil {
		return ""
	}
	parts := make([]string, 0, 3)
	if agent := AgentLabel(strings.TrimSpace(m.AgentKind)); agent != "" {
		parts = append(parts, agent)
	}
	if model := ShortModel(m.Model); model != "" {
		parts = append(parts, model)
	}
	if effort := strings.TrimSpace(m.Effort); effort != "" {
		parts = append(parts, effort)
	}
	if len(parts) == 0 {
		return m.ID
	}
	return strings.Join(parts, " · ")
}
