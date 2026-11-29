package model

import (
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/timeline"
	"github.com/google/uuid"
)

func TestNativeCompactionEncryptedFailureExposesLatestRecovery(t *testing.T) {
	failed := normalizeFixture(t, `{
		"turnId":"01a22136-aaaa-7df3-bd8c-e1f08612a78d",
		"status":"failed",
		"error":{"message":"The encrypted content gAAA...FS8= could not be verified. Reason: Encrypted content could not be decrypted or parsed."},
		"items":[{"id":"compact","type":"userMessage","content":[{"type":"text","text":"/compact 保留主要历史、当前目标、关键决策和最新结果，重点压缩执行过程与工具输出。\n\n压缩完成后，请按以下用户指示继续：\n继续补测试"}]}]
	}`)
	state := jsoncompat.NewObject()
	state.Set("turns", &jsoncompat.Array{Items: []any{failed}})
	view := NormalizeState(state, true)
	recovery := obj(view.MustGet("nativeCompactionRecovery"))
	if recovery == nil || recovery.MustGet("turnId") != failed.MustGet("turnId") ||
		recovery.MustGet("requestId") != failed.MustGet("turnId") ||
		!strings.Contains(recovery.MustGet("prompt").(string), "继续补测试") {
		t.Fatalf("原生压缩恢复标记错误: %s", jsoncompat.EncodeCompact(view))
	}

	completed := normalizeFixture(t, `{"turnId":"later","status":"completed","items":[{"id":"answer","type":"agentMessage","text":"后续已成功"}]}`)
	state.Set("turns", &jsoncompat.Array{Items: []any{failed, completed}})
	if got := NormalizeState(state, true).MustGet("nativeCompactionRecovery"); got != nil {
		t.Fatalf("较早失败不应触发恢复: %s", jsoncompat.EncodeCompact(got))
	}

	failed.Set("error", normalizeFixture(t, `{"message":"ordinary failure"}`))
	state.Set("turns", &jsoncompat.Array{Items: []any{failed}})
	if got := NormalizeState(state, true).MustGet("nativeCompactionRecovery"); got != nil {
		t.Fatalf("普通压缩错误不应触发加密恢复: %s", jsoncompat.EncodeCompact(got))
	}
	failed.Set("error", normalizeFixture(t, `{"message":"The encrypted content could not be decrypted or parsed"}`))
	failed.Set("items", &jsoncompat.Array{Items: []any{normalizeFixture(t, `{"id":"ordinary","type":"userMessage","content":[{"type":"text","text":"继续"}]}`)}})
	if got := NormalizeState(state, true).MustGet("nativeCompactionRecovery"); got != nil {
		t.Fatalf("非压缩回合不应触发恢复: %s", jsoncompat.EncodeCompact(got))
	}
}

func TestBareCompactionWithInstructionsKeepsStableRecoveryID(t *testing.T) {
	state := normalizeFixture(t, `{"id":"thread-a","turns":[{"turnId":"native-turn","status":"failed","error":{"message":"encrypted content could not be verified"},"items":[{"type":"userMessage","content":[{"type":"text","text":"/compact\n\n压缩完成后，请按以下用户指示继续：\n运行测试"}]}]}]}`)
	get := func() string {
		t.Helper()
		recovery := obj(NormalizeState(state, false).MustGet("nativeCompactionRecovery"))
		if recovery == nil || !strings.HasSuffix(recovery.MustGet("prompt").(string), "运行测试") {
			t.Fatal("missing bare command or instructions")
		}
		return recovery.MustGet("requestId").(string)
	}
	id := get()
	if _, err := uuid.Parse(id); err != nil || get() != id {
		t.Fatal("recovery needs a stable creation request ID")
	}
	state.Set("id", "thread-b")
	if get() == id {
		t.Fatal("synthetic turn IDs from different threads collided")
	}
}

func TestContextCompactionUsesCompletionFlagAndParentTurn(t *testing.T) {
	for _, scenario := range []struct {
		name, turn, fields, status, label string
	}{
		{"active", "inProgress", `"completed":false,"source":"automatic"`, "inProgress", "压缩中"},
		{"done", "inProgress", `"completed":true,"source":"manual"`, "completed", "已完成"},
		{"history", "completed", `"source":"automatic"`, "completed", "已完成"},
		{"historyActiveTurn", "inProgress", `"source":"automatic"`, "completed", "已完成"},
		{"completedTurn", "completed", `"completed":false`, "completed", "已完成"},
		{"interrupted", "interrupted", `"completed":false`, "interrupted", "已中断"},
		{"failed", "failed", `"completed":false`, "interrupted", "已中断"},
		{"finishedBeforeFailure", "failed", `"completed":true`, "completed", "已完成"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			value, err := jsoncompat.Unmarshal([]byte(`{"type":"contextCompaction","id":"internal-compaction-id","startedAtMs":123,` + scenario.fields + `}`))
			if err != nil {
				t.Fatal(err)
			}
			item := value.(*jsoncompat.Object)
			turn := jsoncompat.NewObject()
			turn.Set("turnId", "turn")
			turn.Set("status", scenario.turn)
			turn.Set("items", &jsoncompat.Array{Items: []any{item}})
			state := jsoncompat.NewObject()
			state.Set("turns", &jsoncompat.Array{Items: []any{turn}})
			view := NormalizeState(state, true)
			view.Set("sequence", jsoncompat.Num(1))
			projection := timeline.New(func() string { return "compaction" })
			projection.Update(view)
			row := projection.Page(10, "").MustGet("rows").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
			text := row.MustGet("text").(string)
			if row.MustGet("status") != scenario.status || row.MustGet("title") != "上下文压缩" || !strings.Contains(text, "压缩状态："+scenario.label) {
				t.Fatalf("压缩状态投影错误: %s", jsoncompat.EncodeCompact(row))
			}
			for _, internal := range []string{"contextCompaction", "internal-compaction-id", "startedAtMs", "{"} {
				if strings.Contains(text, internal) {
					t.Fatalf("压缩正文仍在显示原始字段: %s", text)
				}
			}
			if item.MustGet("source") == "manual" && !strings.Contains(text, "触发方式：手动") {
				t.Fatalf("缺少手动触发来源: %s", text)
			}
			if item.MustGet("source") == "automatic" && !strings.Contains(text, "触发方式：自动") {
				t.Fatalf("缺少自动触发来源: %s", text)
			}
		})
	}
}
