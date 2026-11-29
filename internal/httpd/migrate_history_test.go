package httpd

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

func migrationHistoryView(entries ...migrationEntry) *jsoncompat.Object {
	view := jsoncompat.NewObject()
	view.Set("title", "设计渠道列表的独立子代理配置标签页")
	view.Set("cwd", "/tmp/ccx-v3-lean")
	messages := &jsoncompat.Array{}
	for _, entry := range entries {
		message := jsoncompat.NewObject()
		message.Set("role", entry.role)
		message.Set("text", entry.text)
		messages.Items = append(messages.Items, message)
	}
	turn := jsoncompat.NewObject()
	turn.Set("messages", messages)
	view.Set("turns", &jsoncompat.Array{Items: []any{turn}})
	return view
}

func TestMigrationHistoryFlattensNestedLegacyTranscripts(t *testing.T) {
	question := "现在子代理模型选择放在渠道编辑里面了？这就不对了。如果设计为在渠道列表页面提供单独的tab切换调整子代理渠道排序和开关呢？"
	answer := "我先核对当前实现，以及子代理渠道开关、排序和普通调度之间的关系，再判断独立 tab 应该控制哪些内容。"
	text := "【从 Codex 迁移的会话】\n标题：设计渠道列表的独立子代理配置标签页\n目录：/tmp/ccx-v3-lean\n\n用户：" + question + "\n助手：" + answer
	for _, label := range []string{"Codex", "Kimi", "Codex"} {
		text = "【从 " + label + " 迁移的会话】\n标题：设计渠道列表的独立子代理配置标签页\n目录：/tmp/ccx-v3-lean\n（转录过长，内容已截断）\n\n用户：" + text
	}
	for _, scope := range []string{"main", "full", "latest"} {
		entries, truncated := migrationTranscript(migrationHistoryView(migrationEntry{"user", text}), scope)
		if len(entries) != 2 || entries[0] != (migrationEntry{"user", question}) || entries[1] != (migrationEntry{"assistant", answer}) || !truncated {
			t.Fatalf("%s lost original exchange: entries=%+v truncated=%v", scope, entries, truncated)
		}
	}
}

func TestMigrationHistoryRepeatedTransfersPreserveDialogueAndInstructions(t *testing.T) {
	question := "在渠道列表提供独立 tab，调整子代理渠道的排序和开关。"
	answer := "关键结论：子代理调度与普通渠道调度分别配置。\n```text\n用户：代码里的角色标签\n助手：保持代码原样\n```\n已完成方案，下一步实现。"
	for _, scope := range []string{"main", "full"} {
		t.Run(scope, func(t *testing.T) {
			view := migrationHistoryView(migrationEntry{"user", question}, migrationEntry{"assistant", answer})
			for round := 0; round < 10; round++ {
				locale, label := "zh-CN", "Codex"
				if round%2 == 1 {
					locale, label = "en-US", "Kimi"
				}
				instructions := fmt.Sprintf("第 %d 次后续指示：保持渠道列表的独立 tab。", round)
				text := migrationMessage(label, view, locale, scope, instructions)
				if len(text) > 100000 || !utf8.ValidString(text) {
					t.Fatalf("round %d invalid wire text: bytes=%d", round, len(text))
				}
				view = migrationHistoryView(migrationEntry{"user", text}, migrationEntry{"assistant", fmt.Sprintf("第 %d 次回复：继续实现。", round)})
				entries, truncated := migrationTranscript(view, scope)
				if truncated || len(entries) != 4+2*round || entries[0] != (migrationEntry{"user", question}) || entries[1] != (migrationEntry{"assistant", answer}) || entries[len(entries)-2] != (migrationEntry{"user", instructions}) {
					t.Fatalf("round %d changed dialogue: entries=%+v truncated=%v", round, entries, truncated)
				}
			}
		})
	}
}

func TestMigrationHistoryLatestUsesRestoredQuestion(t *testing.T) {
	view := migrationHistoryView(
		migrationEntry{"user", "最初的问题"}, migrationEntry{"assistant", "最初的回答"},
		migrationEntry{"user", "更正：排序必须独立"}, migrationEntry{"assistant", "最新关键结论"})
	for _, locale := range []string{"zh-CN", "en-US"} {
		for _, sourceScope := range []string{"main", "latest"} {
			for _, instructions := range []string{"", "继续验证独立排序"} {
				text := migrationMessage("Codex", view, locale, sourceScope, instructions)
				entries, _ := migrationTranscript(migrationHistoryView(migrationEntry{"user", text}, migrationEntry{"assistant", "迁移后的回复"}), "latest")
				if instructions == "" {
					if len(entries) != 3 || entries[0] != (migrationEntry{"user", "更正：排序必须独立"}) || entries[1] != (migrationEntry{"assistant", "最新关键结论"}) || entries[2].text != "迁移后的回复" {
						t.Fatalf("%s/%s latest=%+v", locale, sourceScope, entries)
					}
				} else if len(entries) != 2 || entries[0] != (migrationEntry{"user", instructions}) || entries[1].text != "迁移后的回复" {
					t.Fatalf("%s/%s instructions=%+v", locale, sourceScope, entries)
				}
			}
		}
	}
}

func TestMigrationHistoryLeavesOrdinaryMessagesUntouched(t *testing.T) {
	for _, text := range []string{
		"用户：原始问题\n助手：这是用户写的示例",
		"【从 Codex 迁移的会话】\n标题：缺少目录的普通消息\n用户：仍然是原文",
		"请检查下面的转录：\n【从 Codex 迁移的会话】\n标题：示例\n目录：/tmp/example\n用户：示例问题",
		"```text\n【从 Codex 迁移的会话】\n标题：示例\n目录：/tmp/example\n用户：示例问题\n```",
	} {
		entries, truncated := migrationTranscript(migrationHistoryView(migrationEntry{"user", text}), "main")
		if truncated || len(entries) != 1 || entries[0] != (migrationEntry{"user", text}) {
			t.Fatalf("ordinary message changed: entries=%+v truncated=%v", entries, truncated)
		}
		for _, locale := range []string{"zh-CN", "en-US"} {
			wire := migrationMessage("Codex", migrationHistoryView(migrationEntry{"user", text}), locale, "main", "")
			entries, truncated = migrationTranscript(migrationHistoryView(migrationEntry{"user", wire}), "main")
			if truncated || len(entries) != 1 || entries[0] != (migrationEntry{"user", text}) {
				t.Fatalf("%s round trip changed ordinary message: entries=%+v truncated=%v", locale, entries, truncated)
			}
		}
	}
}

func TestMigrationHistoryPreservesInstructionRoleLabels(t *testing.T) {
	instructions := "按下面的格式展示：\n用户：原始要求\nAssistant: 关键回复\n\n【用户后续指示】\n这是指示正文里的示例。"
	for _, locale := range []string{"zh-CN", "en-US"} {
		text := migrationMessage("Kimi", migrationHistoryView(migrationEntry{"user", "原始问题"}), locale, "main", instructions)
		entries, truncated := migrationTranscript(migrationHistoryView(migrationEntry{"user", text}), "main")
		if truncated || len(entries) != 2 || entries[1] != (migrationEntry{"user", instructions}) {
			t.Fatalf("%s instructions split into messages: entries=%+v truncated=%v", locale, entries, truncated)
		}
	}
}

func TestMigrationHistoryReadsFramedTranscriptInsideLegacyWrapper(t *testing.T) {
	question := "原始问题\n用户：正文中的角色标签"
	inner := migrationMessage("Codex", migrationHistoryView(migrationEntry{"user", question}, migrationEntry{"assistant", "关键回答"}), "en-US", "main", "继续验证")
	outer := "【从 Kimi 迁移的会话】\n标题：标题\n目录：/tmp/project\n\n用户：" + inner + "\n助手：外层回复"
	entries, truncated := migrationTranscript(migrationHistoryView(migrationEntry{"user", outer}), "main")
	if truncated || len(entries) != 4 || entries[0] != (migrationEntry{"user", question}) || entries[1] != (migrationEntry{"assistant", "关键回答"}) || entries[2] != (migrationEntry{"user", "继续验证"}) || entries[3] != (migrationEntry{"assistant", "外层回复"}) {
		t.Fatalf("mixed formats changed dialogue: entries=%+v truncated=%v", entries, truncated)
	}
}

func TestMigrationHistoryDamagedFramePreservesSourceText(t *testing.T) {
	question := "用户：正文中的角色标签\nAssistant: 正文中的回复示例"
	text := migrationMessage("Codex", migrationHistoryView(migrationEntry{"user", question}), "zh-CN", "main", "")
	text = strings.Replace(text, fmt.Sprintf("user:%d", len(question)), fmt.Sprintf("user:%d", len(question)+1), 1)
	entries, truncated := migrationTranscript(migrationHistoryView(migrationEntry{"user", text}), "main")
	if truncated || len(entries) != 1 || entries[0] != (migrationEntry{"user", text}) {
		t.Fatalf("damaged frame discarded or split text: entries=%+v truncated=%v", entries, truncated)
	}
}

func TestMigrationHistoryBudgetKeepsOriginalTaskAndFinalReply(t *testing.T) {
	question := "ORIGINAL_TASK：在渠道列表页面独立配置子代理渠道排序和开关。"
	view := migrationHistoryView(migrationEntry{"user", question}, migrationEntry{"assistant", "KEY_REPLY：配置应与普通调度分离。"})
	text := migrationMessage("Codex", view, "zh-CN", "full", "")
	text = "【从 Kimi 迁移的会话】\n标题：标题\n目录：/tmp/project\n\n用户：" + text + "\n助手：" + strings.Repeat("冗长进度说明。", 15000)
	view = migrationHistoryView(migrationEntry{"user", text}, migrationEntry{"user", "LATEST_QUESTION：继续完成验证。"}, migrationEntry{"assistant", "FINAL_ANSWER：" + strings.Repeat("结论细节。", 15000) + "END_OF_RESULT"})
	for _, scope := range []string{"main", "full"} {
		message := migrationMessage("Codex", view, "zh-CN", scope, strings.Repeat("后续指示。", 1500))
		if len(message) > 100000 || !utf8.ValidString(message) {
			t.Fatalf("%s invalid wire text: bytes=%d", scope, len(message))
		}
		for _, needle := range []string{question, "KEY_REPLY", "LATEST_QUESTION", "FINAL_ANSWER", "END_OF_RESULT", "内容已截断"} {
			if !strings.Contains(message, needle) {
				t.Fatalf("%s lost %q", scope, needle)
			}
		}
	}
}

func TestMigrationHistoryActivityCutAtSpaceRoundTrips(t *testing.T) {
	view := migrationHistoryView(migrationEntry{"user", "原始问题"})
	messages := view.MustGet("turns").(*jsoncompat.Array).Items[0].(*jsoncompat.Object).MustGet("messages").(*jsoncompat.Array)
	activity := jsoncompat.NewObject()
	activity.Set("role", "activity")
	activity.Set("title", "执行命令")
	activity.Set("text", strings.Repeat("a", 113)+" --flag value")
	messages.Items = append(messages.Items, activity)
	text := migrationMessage("Codex", view, "zh-CN", "full", "")
	entries, _ := migrationTranscript(migrationHistoryView(migrationEntry{"user", text}), "full")
	if len(entries) != 2 || entries[0] != (migrationEntry{"user", "原始问题"}) || entries[1].role != "activity" || strings.HasSuffix(entries[1].text, " ") {
		t.Fatalf("activity cut at a space broke the frame: %+v", entries)
	}
}

func TestMigrationHistoryDecodesLegacyUntrimmedFrame(t *testing.T) {
	text := "【从 Codex 迁移的会话】\n标题：标题\n目录：/tmp\n\n" + migrationHistoryFramePrefix + "user:6 activity:4\"\n\n用户：问题\n操作：abc \n\n以上是从 Codex 迁移过来的会话转录，请在此基础上继续。"
	entries, _ := migrationTranscript(migrationHistoryView(migrationEntry{"user", text}), "full")
	if len(entries) != 2 || entries[0] != (migrationEntry{"user", "问题"}) || entries[1] != (migrationEntry{"activity", "abc"}) {
		t.Fatalf("legacy frame not restored: %+v", entries)
	}
	// A later migration framed that undecodable transcript as one user entry.
	outer := "【从 Kimi 迁移的会话】\n标题：标题\n目录：/tmp\n\n" + migrationHistoryFramePrefix + fmt.Sprintf("user:%d assistant:6\"\n\n用户：%s\n助手：后续\n\n以上是从 Kimi 迁移过来的会话转录，请在此基础上继续。", len(text), text)
	entries, _ = migrationTranscript(migrationHistoryView(migrationEntry{"user", outer}), "full")
	if fmt.Sprint(entries) != fmt.Sprint([]migrationEntry{{"user", "问题"}, {"activity", "abc"}, {"assistant", "后续"}}) {
		t.Fatalf("envelope inside a frame not unwrapped: %+v", entries)
	}
}

func TestMigrationHarnessRecordsAreNotUserQuestions(t *testing.T) {
	view := migrationHistoryView(
		migrationEntry{"user", "# AGENTS.md instructions for /tmp/ccx\n\n<INSTRUCTIONS>\n" + strings.Repeat("规则。", 2000) + "\n</INSTRUCTIONS>"},
		migrationEntry{"user", "治理架构复杂度"},
		migrationEntry{"assistant", "已派出子代理复核。"},
		migrationEntry{"user", "<subagent_notification>\n{\"agent_path\":\"a1\",\"status\":{\"completed\":\"复核通过，发现 3 个问题。\"}}\n</subagent_notification>"},
		migrationEntry{"user", "[Request interrupted by user]"},
		migrationEntry{"assistant", "最终结论"},
	)
	for _, scope := range []string{"main", "full", "latest"} {
		entries, _ := migrationTranscript(view, scope)
		joined := ""
		for _, entry := range entries {
			joined += entry.role + ":" + entry.text + "\n"
			if entry.role == "user" && entry.text != "治理架构复杂度" {
				t.Fatalf("%s kept a harness record as a user question: %+v", scope, entries)
			}
		}
		if len(entries) == 0 || entries[0] != (migrationEntry{"user", "治理架构复杂度"}) || strings.Contains(joined, "AGENTS.md") || !strings.HasSuffix(joined, "assistant:最终结论\n") {
			t.Fatalf("%s anchors wrong: %s", scope, joined)
		}
		if scope != "latest" && (!strings.Contains(joined, "activity:子代理结果：复核通过，发现 3 个问题。\n") || !strings.Contains(joined, "activity:[Request interrupted by user]\n")) {
			t.Fatalf("%s lost subagent result or interruption: %s", scope, joined)
		}
	}
}

func TestLatestRecoveryUsesSavedDialogueBeforeFailedCompact(t *testing.T) {
	raw := storedDialogue + `{"type":"event_msg","payload":{"type":"task_started","turn_id":"compact-turn"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"/compact 只保留最新提问和结果，其余历史尽量压缩。\n\n压缩完成后，请按以下用户指示继续：\n查阅测试报告"}]}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"compact-turn","error":{"message":"encrypted content could not be verified"}}}
`
	view := buildHistoryView(store.History("chat", jsoncompat.NewObject(), []byte(raw), nil))
	if view.MustGet("nativeCompactionRecovery") == nil {
		t.Fatal("failed compaction was not found in saved history")
	}
	message := migrationMessage("Codex", view, "zh-CN", "latest", "查阅测试报告")
	if !strings.Contains(message, "磁盘上的提问") || !strings.Contains(message, "磁盘上的回答") || strings.Contains(message, "/compact") || strings.Count(message, "查阅测试报告") != 1 {
		t.Fatalf("unexpected recovery transcript: %s", message)
	}
}

func TestMigrationKeepsUserQuestionAboutAgentsInstructions(t *testing.T) {
	block := "# AGENTS.md instructions for /work\n\n<INSTRUCTIONS>\nUse gofmt.\n</INSTRUCTIONS>"
	for _, text := range []string{block + "\n\n请审查以上规则是否覆盖子目录", "# AGENTS.md instructions for /work\n请解释这个标题"} {
		entry := migrationEntry{"user", text}
		entries, _ := migrationTranscript(migrationHistoryView(entry), "latest")
		if len(entries) != 1 || entries[0] != entry {
			t.Fatalf("user's question about quoted instructions was changed: %#v", entries)
		}
	}
}

func TestMigrationStripsReplyConventionFromRestoredQuestions(t *testing.T) {
	hint := textutil.ArtifactPathHint
	legacy := "（网关约定）完成任务后，请在回复末尾列出你产出或修改的文件路径；引用图片请使用 Markdown 图片语法（相对工作目录的路径或绝对路径），以便手机端预览。"
	view := migrationHistoryView(
		migrationEntry{"user", "原始问题\n" + hint},
		migrationEntry{"assistant", "回答一"},
		migrationEntry{"user", "关于" + hint + "的讨论"},
		migrationEntry{"user", hint},
		migrationEntry{"assistant", "回答二"},
		migrationEntry{"user", "旧版问题\n" + legacy},
	)
	view.Set("title", "原始问题 （回复格式约定）如果你…")
	inner := migrationMessage("Kimi", view, "zh-CN", "main", "")
	if strings.Contains(strings.Split(inner, "\n")[1], "回复格式约定") {
		t.Fatalf("title line kept the convention: %q", strings.Split(inner, "\n")[1])
	}
	entries, _ := migrationTranscript(migrationHistoryView(migrationEntry{"user", inner}), "main")
	want := []migrationEntry{{"user", "原始问题"}, {"assistant", "回答一"}, {"user", "关于" + hint + "的讨论"}, {"assistant", "回答二"}, {"user", "旧版问题"}}
	if fmt.Sprint(entries) != fmt.Sprint(want) {
		t.Fatalf("restored entries=%+v", entries)
	}
	// Gateways before this fix framed the convention inside user entries.
	question := "旧帧问题\n" + hint
	old := "【从 Codex 迁移的会话】\n标题：标题\n目录：/tmp\n\n" + migrationHistoryFramePrefix + fmt.Sprintf("user:%d assistant:6\"\n\n用户：%s\n助手：回答\n\n以上是从 Codex 迁移过来的会话转录，请在此基础上继续。", len(question), question)
	entries, _ = migrationTranscript(migrationHistoryView(migrationEntry{"user", old}), "main")
	if fmt.Sprint(entries) != fmt.Sprint([]migrationEntry{{"user", "旧帧问题"}, {"assistant", "回答"}}) {
		t.Fatalf("legacy frame kept the convention: %+v", entries)
	}
}
