package artifacts

import (
	"path/filepath"
	"strconv"
	"testing"
)

func TestCollectFileCitationVariants(t *testing.T) {
	root := t.TempDir()
	report := filepath.Join(root, "report.pdf")
	writeFile(t, report, []byte("%PDF"))
	source := filepath.Join(root, "src", "app.rs")
	writeFile(t, source, []byte("fn main() {}\n"))
	located := source + ":10:2-20:4"
	text := ":::zcode-file-citation{path='report.pdf' purpose='source'}\n" +
		":codex-file-citation{path=" + strconv.Quote(located) + "}\n" +
		"\\:codex-file-citation{path=" + strconv.Quote(filepath.Join(root, "report.pdf")) + "}"
	files := Collect(viewWithAgentText(t, text), root)
	if len(files) != 2 {
		t.Fatalf("files=%+v", files)
	}
	entry, ok := files[ID(source)]
	if !ok || entry.Reference != located || entry.Name != "app.rs" {
		t.Fatalf("located citation entry=%+v ok=%v", entry, ok)
	}
	if entry, ok := files[ID(report)]; !ok || entry.Reference != "report.pdf" {
		t.Fatalf("single-quoted citation entry=%+v ok=%v", entry, ok)
	}
}

func TestCollectCodexInlineVisualizationDirective(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const thread = "01a1b9ac-7e9e-77e2-9654-60da56c07027"
	day := filepath.Join(home, ".codex", "visualizations", "2026", "11", "08")
	dir := filepath.Join(day, thread)
	chart := filepath.Join(dir, "chart.html")
	writeFile(t, chart, []byte("<html>chart</html>"))
	writeFile(t, filepath.Join(dir, "notes.txt"), []byte("notes"))
	other := filepath.Join(day, "019e60fc-0518-7c21-9596-980fe97225ba", "secret.html")
	writeFile(t, other, []byte("<html>other thread</html>"))
	for _, directive := range []string{
		"前文\n::codex-inline-vis{file=\"chart.html\"}\n后文",
		":::codex-inline-vis{file=" + strconv.Quote(chart) + "}",
	} {
		view := viewWithAgentText(t, directive)
		view.Set("id", thread)
		files := Collect(view, "")
		entry, ok := files[ID(chart)]
		if !ok || len(files) != 1 || entry.Image || entry.Name != "chart.html" {
			t.Fatalf("%s: files=%+v", directive, files)
		}
	}
	// 只认该聊天目录里的单个 .html；别的线程、目录外和非 html 文件都不登记。
	for _, directive := range []string{
		`::codex-inline-vis{file="../019e60fc-0518-7c21-9596-980fe97225ba/secret.html"}`,
		"::codex-inline-vis{file=" + strconv.Quote(other) + "}",
		`::codex-inline-vis{file="notes.txt"}`,
		`::codex-inline-vis{file="missing.html"}`,
		`::codex-inline-vis{}`,
	} {
		view := viewWithAgentText(t, directive)
		view.Set("id", thread)
		if files := Collect(view, ""); len(files) != 0 {
			t.Errorf("%s leaked files: %+v", directive, files)
		}
	}
	// 找不到该聊天的可视化目录时不回退到工作目录。
	cwd := t.TempDir()
	local := filepath.Join(cwd, "chart.html")
	writeFile(t, local, []byte("<html>workspace copy</html>"))
	view := viewWithAgentText(t, "::codex-inline-vis{file=\"chart.html\"}")
	view.Set("id", "019e60fc-0518-7c21-9596-980fe97225ba")
	if files := Collect(view, cwd); len(files) != 0 {
		t.Fatalf("inline-vis fell back to the workspace: %+v", files)
	}
	// 工作目录里的文件仍可由普通 Markdown 链接引用。
	files := Collect(viewWithAgentText(t, "[chart](chart.html)"), cwd)
	if len(files) != 1 {
		t.Fatalf("markdown link in cwd must still resolve: %+v", files)
	}
}
