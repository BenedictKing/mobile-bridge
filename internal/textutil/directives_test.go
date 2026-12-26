package textutil

import (
	"reflect"
	"strings"
	"testing"
)

func TestScanAssistantDirectiveFollowsCodexGrammar(t *testing.T) {
	// Cases from codex-rs/tui/src/assistant_directives_tests.rs.
	remaining := " remaining text"
	comment := `:::code-comment{title="Fix class" body="Keep \"px-${size}\" literal." file="C:\Users\me\app.ts" start=10 priority=2}`
	directive, ok := ScanAssistantDirective(comment+remaining, 0, true)
	want := map[string]string{
		"title": "Fix class", "body": `Keep "px-${size}" literal.`, "file": `C:\Users\me\app.ts`, "start": "10", "priority": "2",
	}
	if !ok || directive.Name != "code-comment" || !reflect.DeepEqual(directive.Attrs, want) || directive.Start != 0 || directive.End != len(comment) {
		t.Fatalf("comment directive=%+v ok=%v", directive, ok)
	}
	// Git receipts keep backslashes: \" is not an escape, so the quote right
	// after the backslash closes cwd and the value keeps its trailing slash.
	receipt := `::git-create-pr{cwd="/repo\" branch="feature/report" isDraft=true}`
	directive, ok = ScanAssistantDirective(receipt, 0, false)
	want = map[string]string{"cwd": "/repo\\", "branch": "feature/report", "isDraft": "true"}
	if !ok || directive.Name != "git-create-pr" || !reflect.DeepEqual(directive.Attrs, want) || directive.End != len(receipt) {
		t.Fatalf("receipt directive=%+v ok=%v", directive, ok)
	}
	directive, ok = ScanAssistantDirective(`:artifact{path='Quarterly Report.xlsx' label='team\'s report' sheet='Revenue' range='A1:D8'}`, 0, true)
	if !ok || directive.Attrs["label"] != "team's report" || directive.Attrs["path"] != "Quarterly Report.xlsx" {
		t.Fatalf("single-quoted directive=%+v ok=%v", directive, ok)
	}
	directive, ok = ScanAssistantDirective("text "+receipt, 5, false)
	if !ok || directive.Start != 5 || directive.End != 5+len(receipt) || directive.Attrs["branch"] != "feature/report" {
		t.Fatalf("directive after text=%+v ok=%v", directive, ok)
	}
	for _, label := range []string{"Add charts", "Add **revenue charts**", "Inspect `items[0]`", "Inspect [nested [labels]]", `Inspect \] and \[ brackets`, "Type a ` character"} {
		source := ":codex-followup[" + label + "]{prompt=\"Go\"}"
		if directive, ok = ScanAssistantDirective(source, 0, true); !ok || directive.Label != label || directive.End != len(source) {
			t.Errorf("label %q: directive=%+v ok=%v", label, directive, ok)
		}
	}
	if directive, ok = ScanAssistantDirective(`:codex-followup[Format `+"`"+`Sheet1`+"`"+`]{prompt="Format the spreadsheet"}`, 0, false); !ok || directive.Attrs["prompt"] != "Format the spreadsheet" {
		t.Fatalf("unquoted prompt directive=%+v ok=%v", directive, ok)
	}
	for _, source := range []string{
		`::git-push{cwd="/repo" cwd="/other"}`,
		`::git-push{cwd="/repo" branch="feature"`,
		"::git-push[anything]{cwd=/repo branch=main}",
		"::code-comment[anything]{body=comment file=foo}",
		":codex-file-citation[caption]{path=foo}",
		"::::code-comment{title=comment}",
		":artifact{path=/tmp/a path=:artifact{path=/tmp/b}}",
		":artifact{invalid:key=:artifact{path=/tmp/a}}",
		":artifact{path=/tmp/a\nnext=value}",
		":9file{path=/tmp/a}",
		":artifact{path=}",
		":codex-followup[Cross\nline]{prompt=x}",
	} {
		for _, escaped := range []bool{false, true} {
			if directive, ok := ScanAssistantDirective(source, 0, escaped); ok {
				t.Errorf("%q escaped=%v parsed as %+v", source, escaped, directive)
			}
		}
	}
}

func TestAssistantDirectivesListsRequestedNames(t *testing.T) {
	text := "a \\:codex-file-citation{path=/escaped} b :codex-file-citation{path=/tmp/b purpose=\"source\"}" +
		" :::zcode-file-citation{path='/tmp/c'} ::::codex-file-citation{path=/four} ::git-stage{cwd=\"/repo\"} :codex-file-citation{path=/tmp/d}"
	var paths []string
	for _, directive := range AssistantDirectives(text, true, "codex-file-citation", "zcode-file-citation") {
		paths = append(paths, directive.Attrs["path"])
	}
	if want := []string{"/tmp/b", "/tmp/c", "/tmp/d"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths=%v want %v", paths, want)
	}
	if found := AssistantDirectives(text, true, "code-comment"); len(found) != 0 {
		t.Fatalf("other names must be skipped: %+v", found)
	}
	// Git receipts prefer the literal convention, so a trailing backslash survives.
	found := AssistantDirectives(text, false, "git-stage")
	if len(found) != 1 || found[0].Attrs["cwd"] != "/repo" {
		t.Fatalf("receipts=%+v", found)
	}
}

func TestPlainAssistantDirectives(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"citations keep file names and locations",
			"见 :codex-file-citation{path=\"/a/b/报告.pdf\" purpose=\"source\"} 与 :::zcode-file-citation{path='/a/b/app.rs:10:2-20:4'} 与 :codex-file-citation{path=\"https://e.com/x?y=1\"} 与 :codex-file-citation{path=\"C:\\repo\\\"}",
			"见 报告.pdf 与 app.rs:10:2-20:4 与 https://e.com/x?y=1 与 repo"},
		{"followups keep labels, never prompts",
			"接下来：\n- :codex-followup[继续 **回查**]{prompt=\"secret prompt\"} ::git-commit{cwd=\"/r\"}",
			"接下来：\n- 继续 **回查** "},
		{"receipts leave the line, incomplete closed ones too",
			"Done ::git-stage{cwd=\"/r\"} ::git-push{cwd=\"/r\" branch=\"b\"} ::git-anything{a=1} ::git-push{cwd=\"/r\"",
			"Done    ::git-push{cwd=\"/r\""},
		{"comments read like the terminal fallback",
			"::code-comment{title=\"修复\" body=\"说明\" file=\"a/b.ts\" start=3 end=3} ::git-stage{cwd=\"/r\"}\n::code-comment{body=\"只有说明\"}",
			"修复 — a/b.ts:3 — 说明 \n只有说明"},
		{"visualizations and the voice marker drop out",
			"[analysis] ::codex-realtime-inline{}\n正文\n::codex-inline-vis{file=\"chart.html\"}\n\uE200visualize\uE202{\"path\":\"/tmp/chart.html\"}\uE201\n结尾",
			"正文\n结尾"},
		{"voice marker with its tag on the line before",
			"[final]\n::codex-realtime-inline{}\n文本",
			"文本"},
		{"a bracketed first line that is not a tag stays",
			"[Update]\n普通首行",
			"[Update]\n普通首行"},
		{"examples stay literal",
			"```text\n:codex-file-citation{path=\"/a\"}\n```\n`::git-stage{cwd=\"/r\"}` 与 \\:codex-followup[标签]{prompt=\"x\"} 与 :codex-followup[]{prompt=\"x\"} 与 ::codex-realtime-inline{}\n[标签](codex://threads/019e60fc-0518-7c21-9596-980fe97225ba)",
			"```text\n:codex-file-citation{path=\"/a\"}\n```\n`::git-stage{cwd=\"/r\"}` 与 \\:codex-followup[标签]{prompt=\"x\"} 与 :codex-followup[]{prompt=\"x\"} 与 ::codex-realtime-inline{}\n[标签](codex://threads/019e60fc-0518-7c21-9596-980fe97225ba)"},
		{"voice marker alone on a not-first line stays",
			"Intro\n::codex-realtime-inline{}\nText",
			"Intro\n::codex-realtime-inline{}\nText"},
		{"browser completion markers on their own line drop out",
			"::browser-complete{title=\"Checked browser availability\"}\n\nNext\n:browser-complete{title=\"A\"}\n```\n::browser-complete{title=\"B\"}\n```\nNote ::browser-complete{title=\"C\"}",
			"\nNext\n```\n::browser-complete{title=\"B\"}\n```\nNote ::browser-complete{title=\"C\"}"},
		{"content references drop out, closed or open at the end of the reply",
			"建议一致。\uE200cite\uE202turn707658807view1\uE202turn707658807view0\uE201\n\n探测\uE200cite\uE202turn930589639search0\uE201已处理\n结论\uE200cite\uE202turn707658807vi",
			"建议一致。\n\n探测已处理\n结论"},
		{"a content reference left open before a newline stays; other names close the same way",
			"前文 \uE200cite\uE202turn1view0\n后文 A\uE200memcite\uE202UM\uE2024\uE201B",
			"前文 \uE200cite\uE202turn1view0\n后文 AB"},
		{"content reference examples stay literal",
			"```text\n\uE200cite\uE202t\uE201\n```\n`\uE200cite\uE202t\uE201`",
			"```text\n\uE200cite\uE202t\uE201\n```\n`\uE200cite\uE202t\uE201`"},
	}
	for _, c := range cases {
		if got := PlainAssistantDirectives(c.in); got != c.want {
			t.Errorf("%s: PlainAssistantDirectives(%q)\n = %q\nwant %q", c.name, c.in, got, c.want)
		}
	}
	if got := PlainAssistantDirectives("普通回复"); got != "普通回复" {
		t.Errorf("plain text must pass through: %q", got)
	}
}

func TestPlainMemoryCitation(t *testing.T) {
	block := "<oai-mem-citation>\n<citation_entries>\nMEMORY.md:3881-3881|note=[定位网页精炼本地回放及已有验证入口]\n</citation_entries>\n<rollout_ids>\n01a1dfad-fbbc-70b1-ae07-90c23ec83ee2\n</rollout_ids>\n</oai-mem-citation>"
	for _, c := range []struct{ in, want string }{
		{"正文\n\n" + block, "正文\n\n"},
		{"正文\n" + block + "\n后续", "正文\n后续"},
		{block, ""},
	} {
		if got := PlainAssistantDirectives(c.in); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	for _, input := range []string{"```xml\n" + block + "\n```", strings.TrimSuffix(block, "</oai-mem-citation>")} {
		if got := PlainAssistantDirectives(input); got != input {
			t.Errorf("changed literal example: %q", got)
		}
	}
}

func TestBrowserNotice(t *testing.T) {
	for text, want := range map[string]string{
		`::browser-complete{title="Checked browser availability"}`:     "Checked browser availability",
		"  ::browser-complete{title=\"Found no browser session\"}  \n": "Found no browser session",
		`:browser-complete{title='Paused for a "code"'}`:               `Paused for a "code"`,
		`:::browser-complete{title=Done}`:                              "Done",
		`::browser-complete{title="Paused for a \"code\""}`:            `Paused for a "code"`,
		`::browser-complete{}`:                                         "",
	} {
		if title, ok := BrowserNotice(text); !ok || title != want {
			t.Errorf("BrowserNotice(%q) = %q, %v; want %q, true", text, title, ok, want)
		}
	}
	for _, text := range []string{
		"", "普通回复",
		"Note ::browser-complete{title=\"A\"}",
		"::browser-complete{title=\"A\"} trailing",
		"::browser-complete{title=\"A",
		"::browser-complete{title=\"A\"}\nIntro",
		"\\::browser-complete{title=\"A\"}",
	} {
		if title, ok := BrowserNotice(text); ok {
			t.Errorf("BrowserNotice(%q) = %q, true; want not a notice", text, title)
		}
	}
}

func TestStripBrowserNotices(t *testing.T) {
	cases := []struct{ in, want string }{
		{"::browser-complete{title=\"A\"}\nIntro\n::browser-complete{title=\"B\"}\nOutro", "Intro\nOutro"},
		{"Intro\n::browser-complete{title=\"A\"}", "Intro\n"},
		{"::browser-complete{title=\"A\"}", ""},
		{"```\n::browser-complete{title=\"A\"}\n```", "```\n::browser-complete{title=\"A\"}\n```"},
		{"Note ::browser-complete{title=\"A\"}", "Note ::browser-complete{title=\"A\"}"},
		{"\\::browser-complete{title=\"A\"}", "\\::browser-complete{title=\"A\"}"},
	}
	for _, c := range cases {
		if got := StripBrowserNotices(c.in); got != c.want {
			t.Errorf("StripBrowserNotices(%q)\n = %q\nwant %q", c.in, got, c.want)
		}
	}
	if plain := "普通回复"; StripBrowserNotices(plain) != plain {
		t.Errorf("text without a marker must pass through: %q", StripBrowserNotices(plain))
	}
}
