package team

import "testing"

func TestMemberLabelDerivesFromProfile(t *testing.T) {
	cases := []struct {
		member TeamMember
		want   string
	}{
		{TeamMember{ID: "lead", AgentKind: "kimi", Model: "kimi-code/k3.1-pro", Effort: "high", Name: "主控"}, "Kimi · k3.1-pro · high"},
		{TeamMember{ID: "glm", AgentKind: "zcode", Model: `account:bigmodel-individual-coding-plan\GLM-5.3-Flash`, Effort: "low"}, "ZCode · GLM-5.3-Flash · low"},
		{TeamMember{ID: "dev", AgentKind: "claude"}, "Claude"},
		{TeamMember{ID: "x", AgentKind: "custom-agent", Model: " m1 "}, "custom-agent · m1"},
		{TeamMember{ID: "bare"}, "bare"},
	}
	for _, tc := range cases {
		if got := tc.member.Label(); got != tc.want {
			t.Errorf("%s: Label()=%q，期望 %q（旧备注名不得参与）", tc.member.ID, got, tc.want)
		}
	}
	var missing *TeamMember
	if missing.Label() != "" {
		t.Fatal("nil 成员应返回空展示名")
	}
}
