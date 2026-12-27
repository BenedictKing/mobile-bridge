package team

import (
	"regexp"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

var (
	// 行级标记：标题井号、列表符号、引用符号（下划线不动：标识符里常见）。
	markdownLineMarks = regexp.MustCompile(`^\s{0,3}#{1,6}\s+|^\s*[-*+]\s+|^\s*>\s?`)
	// 行内标记：成对强调符 **、行内代码反引号。
	markdownInlineMarks = regexp.MustCompile("\\*\\*|`+")
	// 链接与图片只留文字：[文字](地址)、![说明](地址)。
	markdownLinks = regexp.MustCompile(`!?\[([^\]\n]*)\]\([^)\n]*\)`)
	// 表格分隔行 |---|:--:| 与代码围栏行 ``` / ~~~ 整行去掉。
	markdownTableRule = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?\s*$`)
	markdownFence     = regexp.MustCompile("^\\s*(```|~~~)")
	// 单元格内的换行标签；前一个分支先吃掉行内代码，里面的 <br> 是示例，保持原文。
	markdownCellBreak = regexp.MustCompile("`+[^`]*`+|(?i:<br\\s*/?>)")
)

// MarkdownPlainText 把 Agent 的 Markdown 结果转成预览、摘要用的纯文本：去掉标题、
// 列表、引用、强调与行内代码标记，链接只留文字，表格行的单元格用「 · 」连接、
// 单元格内的 <br> 换成空格，表格分隔行与代码围栏行整行去掉。保留换行，由调用方决定是否压成一行。
// 完整结果应在界面上按 Markdown 渲染，这里只服务于定高的预览与摘要。
// Codex、ZCode 的回复指令先压成读者看到的样子（textutil.PlainAssistantDirectives）：
// 文件引用只留文件名，后续操作只留标签，评审评论读成一行，Git 回执和记忆引用不出现。
func MarkdownPlainText(text string) string {
	lines := strings.Split(textutil.PlainAssistantDirectives(text), "\n")
	out := lines[:0]
	for _, line := range lines {
		if markdownFence.MatchString(line) || markdownTableRule.MatchString(line) {
			continue
		}
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && len(trimmed) > 1 {
			cells := strings.Split(strings.Trim(trimmed, "|"), "|")
			for i := range cells {
				cells[i] = strings.TrimSpace(cellBreaksToSpaces(cells[i]))
			}
			line = strings.Join(cells, " · ")
		}
		line = markdownLineMarks.ReplaceAllString(line, "")
		line = markdownLinks.ReplaceAllString(line, "$1")
		out = append(out, markdownInlineMarks.ReplaceAllString(line, ""))
	}
	return strings.Join(out, "\n")
}

func cellBreaksToSpaces(cell string) string {
	return markdownCellBreak.ReplaceAllStringFunc(cell, func(match string) string {
		if match[0] == '`' {
			return match
		}
		return " "
	})
}
