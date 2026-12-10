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
		{"见 [规格](docs/a.md) 与 ![图](x.png)", "见 规格 与 图"},
		{"```go\nfunc A() {}\n```", "func A() {}"},
		// 标识符里的下划线、单个星号乘号不动。
		{"snake_case 与 a * b", "snake_case 与 a * b"},
	}
	for _, c := range cases {
		if got := MarkdownPlainText(c.in); got != c.want {
			t.Errorf("MarkdownPlainText(%q) = %q, want %q", c.in, got, c.want)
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
