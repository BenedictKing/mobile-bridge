package httpd

import (
	"net/http"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// legacyTeamCreateBody 把建团请求里的旧写法换成能力档写法，供测试环境的
// request 统一套用（docs/team-member-profiles-design.md）：
//   - 成员的 sessionId 换成 agent（取会话归属的 Agent；解析不到时留空，
//     由生产校验照常拒绝）；
//   - 缺 project 时补测试目录对应的项目空间；
//   - 成员为空时补一名 kimi 负责人（建团必须有 Lead 控制会话）。
//
// 只改 POST /api/teams；body 不是 JSON 对象时原样返回，留给生产代码报错。
func legacyTeamCreateBody(server *Server, method, target, body, projectCwd string) string {
	if method != http.MethodPost || target != "/api/teams" || body == "" {
		return body
	}
	value, err := jsoncompat.Unmarshal([]byte(body))
	if err != nil {
		return body
	}
	object, ok := value.(*jsoncompat.Object)
	if !ok {
		return body
	}
	if stringField(object, "project") == "" && projectCwd != "" {
		object.Set("project", "acp:"+hashProject(projectCwd))
	}
	members, _ := object.MustGet("members").(*jsoncompat.Array)
	if members == nil || len(members.Items) == 0 {
		lead := jsoncompat.NewObject()
		lead.Set("id", "lead")
		lead.Set("agent", "kimi")
		lead.Set("role", "lead")
		lead.Set("name", "负责人")
		object.Set("members", &jsoncompat.Array{Items: []any{lead}})
		return string(jsoncompat.EncodeCompact(object))
	}
	for _, item := range members.Items {
		member, isObject := item.(*jsoncompat.Object)
		if !isObject {
			continue
		}
		sessionID := stringField(member, "sessionId")
		if sessionID == "" {
			continue
		}
		member.Delete("sessionId")
		if stringField(member, "agent") != "" {
			continue
		}
		if kind, known := server.teamMemberKind(sessionID); known {
			member.Set("agent", kind)
		}
	}
	return string(jsoncompat.EncodeCompact(object))
}
