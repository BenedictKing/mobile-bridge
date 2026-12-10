package textutil

import (
	"strings"
	"testing"
)

func TestTitleFromText(t *testing.T) {
	input := "<system-reminder>内部</system-reminder>\n  修复  Kimi\t标题  "
	if got := TitleFromText(input); got != "修复 Kimi 标题" {
		t.Fatalf("title = %q", got)
	}
	if got := TitleFromText("<system-reminder>只有内部内容</system-reminder>"); got != "" {
		t.Fatalf("internal-only title = %q", got)
	}
	long := "123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890"
	if got := []rune(TitleFromText(long)); len(got) != 81 || got[80] != '…' {
		t.Fatalf("long title = %q (%d runes)", string(got), len(got))
	}
}

func TestStripInternalReminders(t *testing.T) {
	input := `<system-reminder>
The todo list has not been updated. Do not show this to the user.
</system-reminder>

<system-reminder>
Another internal note.
</system-reminder>
实际回复 **保留**。`
	if got := StripInternalReminders(input); got != "实际回复 **保留**。" {
		t.Fatalf("filtered text = %q", got)
	}
	plain := "普通 <system-reminder> 文本与 <other>XML</other>"
	if got := StripInternalReminders(plain); got != plain {
		t.Fatalf("ordinary text changed: %q", got)
	}
}

func TestStripInternalRemindersEnvironmentContext(t *testing.T) {
	harnessOnly := `<environment_context>
  <current_date>2026-11-25</current_date>
  <timezone>Asia/Shanghai</timezone>
  <filesystem><workspace_roots><root>/work</root></workspace_roots></filesystem>
</environment_context>`
	if got := StripInternalReminders(harnessOnly); got != "" {
		t.Fatalf("harness-only context = %q", got)
	}
	mixed := harnessOnly + "\n\n产生了bug 压缩后的对话无法开始"
	if got := StripInternalReminders(mixed); got != "产生了bug 压缩后的对话无法开始" {
		t.Fatalf("mixed content = %q", got)
	}
	plain := "讨论 <environment_context> 标签的用法"
	if got := StripInternalReminders(plain); got != plain {
		t.Fatalf("unclosed mention must stay: %q", got)
	}
	if got := TitleFromText(harnessOnly); got != "" {
		t.Fatalf("harness-only title = %q", got)
	}
}

func TestTitleFromTextStripsProtocolWrappers(t *testing.T) {
	cases := []struct{ name, input, want string }{
		{"attributed caveat", `<system-reminder data-role="command-caveat">Caveat: generated locally.</system-reminder>`, ""},
		{"local command", "<command-name>/status</command-name>\n<command-message>status</command-message>\n<command-args></command-args>", ""},
		{"local stdout", "<local-command-stdout>Kept model</local-command-stdout>", ""},
		{"caveat then prompt", `<system-reminder data-role="command-caveat">x</system-reminder>修复列表标题`, "修复列表标题"},
		{"member envelope", "[Team context]\n来源成员：a\n来源任务：lead\n结果\n\n[Assigned task]\n排查失败", "排查失败"},
		{"member envelope with guide", "[Team context]\n以下是依赖任务交付给你的结果；来源会话保存完整过程。\n来源成员：a\n来源任务：lead\n结果\n\n[Assigned task]\n排查失败", "排查失败"},
		{"member delivery envelope", "[Team member]\n完成后把交付写在最后一条回复里：这一条会作为结果交给主控。\n[Assigned task]\n写接口", "写接口"},
		{"nested envelope", "[Team context]\n来源成员：a\n[Assigned task]\n旧任务\n\n[Assigned task]\n新任务", "新任务"},
		{"briefing with header", "[Team delegation]\n你是本次自动规划的 Lead。\n[Assigned task]\n实现头像上传", "实现头像上传"},
		{"briefing without header", "[Team delegation]\n你是本次自动规划的 Lead", ""},
		{"collapsed briefing title", "[Team delegation] 你是本次自动规划的 Lead。以下是启用成员", ""},
		{"review briefing", "[Team review]\n你是本团队的评审成员，本任务只做审查\n[Assigned task]\n审查接口", "审查接口"},
		{"ordinary mention", "修复 [Team context] 显示", "修复 [Team context] 显示"},
		{"user text with envelope word", "[Team review] 帮我整理周报", "[Team review] 帮我整理周报"},
		{"migration", "【从 Kimi 迁移的会话】\n标题：源会话\n目录：/work", "源会话"},
		{"latest migration", "【来自 Kimi 的最新问答】\n标题：源会话\n目录：/work", "源会话"},
		{"fork", "【从 Kimi 分支的会话】\n标题：源会话\n目录：/work", "源会话"},
		{"English migration", "[Session migrated from Kimi]\nTitle: Source chat\nDirectory: /work", "Source chat"},
		{"English latest migration", "[Latest exchange from Kimi]\nTitle: Source chat\nDirectory: /work", "Source chat"},
		{"English fork", "[Session branched from Kimi]\nTitle: Source chat\nDirectory: /work", "Source chat"},
		{"flattened auto title", "【从 Kimi 迁移的会话】 标题：源会话 目录：/work", "源会话"},
		{"header only", "[Session branched from Kimi]", ""},
		{"ordinary migration prose", "[Session migrated from notes]\n整理迁移文档", "[Session migrated from notes] 整理迁移文档"},
	}
	for _, tc := range cases {
		if got := TitleFromText(tc.input); got != tc.want {
			t.Fatalf("%s: title = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := StripInternalReminders(`<system-reminder data-role="x">内部</system-reminder>正文`); got != "正文" {
		t.Fatalf("attributed reminder not stripped: %q", got)
	}
}

func TestShellCommandTitle(t *testing.T) {
	command := "printf '<tag> &'\ngit status"
	header := "! " + command
	full := header + "\n" + shellCommandPrompt + "\n<mobile-bridge-shell>\n<command>printf '&lt;tag&gt; &amp;'\ngit status</command>\n<exit-code>0</exit-code>\n</mobile-bridge-shell>"
	if got, want := TitleFromText(full), TitleFromText(header); got != want {
		t.Fatalf("shell title = %q, want %q", got, want)
	}
	flattened := "! git status " + shellCommandPrompt + " <mobile-bridge-shell> …"
	if got := CleanTitle(flattened); got != "! git status" {
		t.Fatalf("flattened shell title = %q", got)
	}
	longHeader := "! " + strings.Repeat("x", 120)
	longFull := longHeader + "\n" + shellCommandPrompt + "\n<mobile-bridge-shell>\n</mobile-bridge-shell>"
	if got, want := TitleFromText(longFull), TitleFromText(longHeader); got != want {
		t.Fatalf("long shell title = %q, want %q", got, want)
	}
	ordinary := "! 以下是用户通过 ! 直接执行的终端命令及结果。是什么意思"
	if got := TitleFromText(ordinary); got != ordinary {
		t.Fatalf("ordinary bang title changed: %q", got)
	}
}

func TestCleanTitle(t *testing.T) {
	long := strings.Repeat("长", 90)
	if got := CleanTitle(long); got != long {
		t.Fatalf("ordinary title must stay untouched and untruncated: %d runes", len([]rune(got)))
	}
	if got := CleanTitle("[Team delegation] 你是本次自动规划的 Lead"); got != "" {
		t.Fatalf("protocol-only title = %q", got)
	}
	if got := CleanTitle(`<system-reminder data-role="command-caveat">c</system-reminder>真实标题`); got != "真实标题" {
		t.Fatalf("polluted title = %q", got)
	}
}

func TestStripArtifactPathHint(t *testing.T) {
	legacy := artifactPathHints[len(artifactPathHints)-1]
	framed := "用户：问题\n" + ArtifactPathHint + "\n助手：回答"
	for input, want := range map[string]string{
		"问题\n" + ArtifactPathHint:        "问题",
		"问题\n" + ArtifactPathHint + "\n": "问题",
		"问题\n" + legacy:                  "问题",
		ArtifactPathHint:                 "",
		"问题 （回复格式约定）如果你…":                "问题",
		"关于（回复格式约定）的讨论":                  "关于（回复格式约定）的讨论",
		"只写了（回复格式约定）":                    "只写了（回复格式约定）",
		"问题 （回复格式约定）请用英文回答":              "问题 （回复格式约定）请用英文回答",
		framed: framed,
		"问题\n" + ArtifactPathHint + "\n/tmp/uploads/a.html\n/tmp/b.png": "问题\n/tmp/uploads/a.html\n/tmp/b.png",
		"问题\n" + ArtifactPathHint + "\n补充说明":                            "问题\n" + ArtifactPathHint + "\n补充说明",
	} {
		if got := StripArtifactPathHint(input); got != want {
			t.Fatalf("StripArtifactPathHint(%q) = %q, want %q", input, got, want)
		}
	}
	if got := StripInternalReminders("问题\n" + ArtifactPathHint + "\n<system-reminder>内部</system-reminder>"); got != "问题" {
		t.Fatalf("timeline text = %q", got)
	}
	if got := CleanTitle("这种jev都不能评估通过吗 （回复格式约定）如果你产出或修改了文件，请在回复末尾用…"); got != "这种jev都不能评估通过吗" {
		t.Fatalf("title = %q", got)
	}
	if got := CleanTitle("【从 Kimi 迁移的会话】\n标题：原始问题 （回复格式约定）如果你…\n目录：/tmp"); got != "原始问题" {
		t.Fatalf("envelope title = %q", got)
	}
}

func TestStripInternalRemindersAgentsInstructions(t *testing.T) {
	block := "# AGENTS.md instructions for /work\n\n<INSTRUCTIONS>\n---\nname: engineer-professional\n---\n\n# 工程师专业版输出样式\n</INSTRUCTIONS>"
	if got := StripInternalReminders(block); got != "" {
		t.Fatalf("injected rule block = %q", got)
	}
	if got := StripInternalReminders(block + "\n\n请审查以上规则是否覆盖子目录"); got != "请审查以上规则是否覆盖子目录" {
		t.Fatalf("question after the block = %q", got)
	}
	if got := TitleFromText(block); got != "" {
		t.Fatalf("injected rule block title = %q", got)
	}
	quoted := "# AGENTS.md instructions for /work\n请解释这个标题"
	if got := StripInternalReminders(quoted); got != quoted {
		t.Fatalf("quoted header changed: %q", got)
	}
	unclosed := block[:len(block)-len("</INSTRUCTIONS>")]
	if got := StripInternalReminders(unclosed); got != unclosed {
		t.Fatalf("unclosed block changed: %q", got)
	}
}

func TestStripLeadingModeMarker(t *testing.T) {
	cases := map[string]string{
		"<thinking_mode>interactive</thinking_mode>":       "",
		"\n<thinking_mode>interactive</thinking_mode>\n正文": "正文",
		"<thinking_mode>inter":                             "",
		"<thinking_mode>interactive\n正文":                   "<thinking_mode>interactive\n正文",
		"正文提到 <thinking_mode>x</thinking_mode>":            "正文提到 <thinking_mode>x</thinking_mode>",
		"普通回复": "普通回复",
	}
	for input, want := range cases {
		if got := StripLeadingModeMarker(input); got != want {
			t.Errorf("StripLeadingModeMarker(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestStripInternalRemindersUnwrapsPastedContent(t *testing.T) {
	pasted := "<pasted_content id=\"539f\">\nWarning: Calling the `verified` parameter\nReport this issue\n</pasted_content>"
	if got := StripInternalReminders(pasted); got != "Warning: Calling the `verified` parameter\nReport this issue" {
		t.Fatalf("应去掉粘贴包装、保留粘贴正文: %q", got)
	}
	if got := StripInternalReminders("看下这段：\n" + pasted + "\n怎么处理"); got != "看下这段：\nWarning: Calling the `verified` parameter\nReport this issue\n怎么处理" {
		t.Fatalf("前后正文应保留: %q", got)
	}
	if got := TitleFromText(pasted); got == "" || strings.Contains(got, "pasted_content") {
		t.Fatalf("标题不应包含粘贴包装: %q", got)
	}
	// Claude 实际写法：闭合标签也带 id。
	if got := StripInternalReminders("前文\n<pasted_content id=\"539f\">\n粘贴正文\n</pasted_content id=\"539f\">"); got != "前文\n粘贴正文" {
		t.Fatalf("闭合标签带 id 也应去掉: %q", got)
	}
	// 正文里提到标签（不独占一行或不成对）原样保留。
	for _, text := range []string{"标题露出了 `<pasted_content id=\"539f\">` 标签", "<pasted_content id=\"x\">\n未闭合的粘贴"} {
		if got := StripInternalReminders(text); got != text {
			t.Fatalf("不应改动正文里的标签提及: %q -> %q", text, got)
		}
	}
}

func TestParseLocalCommand(t *testing.T) {
	cases := []struct {
		text, name, args string
		ok               bool
	}{
		// Built-in commands: name first, indented siblings.
		{"<command-name>/output-style</command-name>\n            <command-message>output-style</command-message>\n            <command-args>default</command-args>", "/output-style", "default", true},
		// Skill commands: message first.
		{"<command-message>doctor</command-message>\n<command-name>/doctor</command-name>\n<command-args>prompt-audit</command-args>", "/doctor", "prompt-audit", true},
		// CodeBuddy: name only, without the slash.
		{"<command-name>status</command-name>", "/status", "", true},
		{"<command-message>doctor</command-message>", "", "", false},
		{"<command-name>/doctor</command-name> 然后帮我看看", "", "", false},
		{"请解释 <command-name>/doctor</command-name>", "", "", false},
	}
	for _, tc := range cases {
		name, args, ok := ParseLocalCommand(tc.text)
		if name != tc.name || args != tc.args || ok != tc.ok {
			t.Errorf("ParseLocalCommand(%q) = %q, %q, %v", tc.text, name, args, ok)
		}
	}
}
