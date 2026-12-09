package acp

import (
	"strings"
	"testing"
)

// Noise lines must not crowd the real failure out of the retained tail.
func TestDrainTailDropsUnexpectedCaseNoise(t *testing.T) {
	var input strings.Builder
	input.WriteString("Error: real failure before noise\n")
	for i := 0; i < 200; i++ {
		input.WriteString(`Unexpected case: {"type":"system","subtype":"permission_check_status"}` + "\n")
	}
	input.WriteString("fatal: process crashed\n")
	output := drainTail(strings.NewReader(input.String()), 2048)
	if strings.Contains(output, "Unexpected case: {") {
		t.Fatalf("noise kept in tail: %q", output)
	}
	if !strings.Contains(output, "Error: real failure before noise") || !strings.Contains(output, "fatal: process crashed") {
		t.Fatalf("real output lost: %q", output)
	}
	if !strings.Contains(output, "已省略 200 行") {
		t.Fatalf("skipped count missing: %q", output)
	}
}

// An over-long noise line spans several buffered chunks; every chunk of it
// is dropped and counted once, and a long ordinary line is kept (tail-limited).
func TestDrainTailHandlesLongLines(t *testing.T) {
	longNoise := "Unexpected case: " + strings.Repeat("x", 10000) + "\n"
	longReal := strings.Repeat("y", 5000) + "\n"
	output := drainTail(strings.NewReader(longNoise+"tail line without newline"), 2048)
	if strings.Contains(output, "xxx") || !strings.Contains(output, "tail line without newline") || !strings.Contains(output, "已省略 1 行") {
		t.Fatalf("long noise line mishandled: %q", output)
	}
	output = drainTail(strings.NewReader(longReal), 2048)
	// 保留的 2048 字节含行尾换行，TrimSpace 后余 2047 个 y。
	if len(output) != 2047 || strings.Trim(output, "y") != "" {
		t.Fatalf("long real line should keep its last 2048 bytes: len=%d", len(output))
	}
}

func TestDrainTailPlainOutputUnchanged(t *testing.T) {
	if got := drainTail(strings.NewReader("  boom\n"), 2048); got != "boom" {
		t.Fatalf("got %q", got)
	}
	if got := drainTail(strings.NewReader(""), 2048); got != "" {
		t.Fatalf("empty stderr should stay silent: %q", got)
	}
}
