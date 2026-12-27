package team

import (
	"strings"
	"testing"
)

func TestMarkdownPlainText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"### 职责摘要\n**结论**：`context.go` 负责拼装", "职责摘要\n结论：context.go 负责拼装"},
		{"- 第一条\n* 第二条\n> 引用", "第一条\n第二条\n引用"},
		{"| 文件 | 职责 |\n|---|:---:|\n| `a.go` | 派发 |", "文件 · 职责\na.go · 派发"},
		// 单元格内的 <br> 是换行；行内代码里和表格以外的是在谈论标签，保持原文。
		{"| 甲<br>乙<BR /> | `<br>` 标签<br/>说明 |\n\n修段首 <br> 的空行", "甲 乙 · <br> 标签 说明\n\n修段首 <br> 的空行"},
		{"见 [规格](docs/a.md) 与 ![图](x.png)", "见 规格 与 图"},
		{"```go\nfunc A() {}\n```", "func A() {}"},
		// 标识符里的下划线、单个星号乘号不动。
		{"snake_case 与 a * b", "snake_case 与 a * b"},
		// Codex 回复指令：引用只留文件名，后续操作只留标签，Git 回执不进预览。
		{"已提交 ::git-stage{cwd=\"/r\"} ::git-push{cwd=\"/r\" branch=\"b\"}\n\n- :codex-followup[回查 **2 项**]{prompt=\"secret\"}\n\n样本：:codex-file-citation{path=\"/a/b/扫描 样本.pdf\" purpose=\"source\"}",
			"已提交  \n\n回查 2 项\n\n样本：扫描 样本.pdf"},
		// Codex 联网来源的内容引用标记是私用区字符，字体里没有字形，不进预览。
		{"**结论**。\uE200cite\uE202turn707658807view1\uE202turn707658807view0\uE201", "结论。"},
	}
	for _, c := range cases {
		if got := MarkdownPlainText(c.in); got != c.want {
			t.Errorf("MarkdownPlainText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Codex 回复指令不进定高预览：Git 回执和后续操作的提示词都不出现。
func TestGraphResultHeadHidesReplyDirectives(t *testing.T) {
	task := &Task{ID: "t", Status: TaskCompleted, Result: "::code-comment{title=\"修复重试\" body=\"只认领一次。\" file=\"a/b.go\" start=3 end=5}\n\n改完了。::git-stage{cwd=\"/repo\"} ::git-push{cwd=\"/repo\" branch=\"feat/x\"}\n\n:codex-followup[继续]{prompt=\"secret prompt\"}\n\n见 :codex-file-citation{path=\"/repo/src/app.rs:10-20\"}"}
	head, _, found := graphResultHead(task)
	if !found {
		t.Fatal("应有结果预览")
	}
	if head != "修复重试 — a/b.go:3-5 — 只认领一次。 改完了。 继续 见 app.rs:10-20" {
		t.Fatalf("预览 = %q", head)
	}
	for _, leak := range []string{"::", ":codex", "secret", "prompt="} {
		if strings.Contains(head, leak) {
			t.Fatalf("预览泄露了 %q: %q", leak, head)
		}
	}
}

// 流程图节点的结果预览是定高纯文本：不能出现 Markdown 源文标记。
func TestGraphResultHeadIsPlainText(t *testing.T) {
	task := &Task{ID: "t", Status: TaskCompleted, Result: "### 职责摘要\n\n**结论**：`scope.go` 负责范围。\n\n| 文件 | 职责 |\n|---|---|\n| scope.go | 范围 |"}
	head, _, found := graphResultHead(task)
	if !found {
		t.Fatal("应有结果预览")
	}
	for _, mark := range []string{"#", "**", "`", "|", "---", "\n"} {
		if strings.Contains(head, mark) {
			t.Fatalf("预览仍含 %q: %q", mark, head)
		}
	}
	if head != "职责摘要 结论：scope.go 负责范围。 文件 · 职责 scope.go · 范围" {
		t.Fatalf("预览 = %q", head)
	}
}
