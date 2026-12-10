package artifacts

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Assistant directives name files in two forms, and those are the only ones the
// gateway resolves: :codex-file-citation{path="…"} (ZCode spells it
// zcode-file-citation) and ::codex-inline-vis{file="chart.html"}. The grammar
// lives in internal/textutil; web/markdown.js renders the same markers.

// inlineVisLine matches the Codex inline visualization directive when it is
// the whole line: ::codex-inline-vis{file="chart.html"}.
var inlineVisLine = regexp.MustCompile(`(?m)^[\t ]*:{1,3}codex-inline-vis\{[^\r\n]*\}[\t ]*\r?$`)

var safeThreadID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// InlineVisualizationPath resolves the file of a Codex inline visualization
// directive. The name is relative to the thread's own visualization directory,
// ~/.codex/visualizations/<Y>/<M>/<D>/<threadID>, and must resolve to a single
// .html file inside it, so the directive never widens access to other files.
func InlineVisualizationPath(threadID, file string) (string, bool) {
	file = strings.TrimSpace(file)
	if file == "" || !safeThreadID.MatchString(threadID) {
		return "", false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	dirs, err := filepath.Glob(filepath.Join(home, ".codex", "visualizations", "*", "*", "*", threadID))
	if err != nil || len(dirs) != 1 {
		return "", false
	}
	dir := Identity(dirs[0])
	if !filepath.IsAbs(file) {
		if file != filepath.Base(file) || !strings.EqualFold(filepath.Ext(file), ".html") {
			return "", false
		}
		file = filepath.Join(dir, file)
	}
	resolved := Identity(file)
	if !within(dir, resolved) || !strings.EqualFold(filepath.Ext(resolved), ".html") {
		return "", false
	}
	return resolved, true
}
