package acpagents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestAgentHistoryReadsCurrentBranchWithoutOwner(t *testing.T) {
	dir := t.TempDir()
	source := NewAgentHistory([]string{"acp-agent", "acp", "--state-dir", dir})
	if source == nil || NewAgentHistory([]string{"acp-agent", "--state-dir", "relative"}) != nil {
		t.Fatal("invalid state directory selection")
	}
	path := filepath.Join(dir, "sessions", "member-1")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	meta := `{"sessionId":"member-1","level":"main","config":{"cwd":"/work","apiKey":"secret-not-visible"},"status":"completed","finish":{"summary":"title"}}`
	if err := os.WriteFile(filepath.Join(path, "agent.json"), []byte(meta), 0600); err != nil {
		t.Fatal(err)
	}
	records := `{"type":"session","id":"member-1"}
{"type":"message","id":"u","parentId":null,"message":{"role":"user","content":"original question"}}
{"type":"message","id":"unused","parentId":"u","message":{"role":"assistant","content":[{"type":"text","text":"discarded reply"}]}}
{"type":"message","id":"answer","parentId":"u","message":{"role":"assistant","content":[{"type":"text","text":"selected reply"}]}}
{"type":"message"`
	if err := os.WriteFile(filepath.Join(path, "pi.jsonl"), []byte(records), 0600); err != nil {
		t.Fatal(err)
	}
	rows := source.List()
	if len(rows) != 1 || rows[0].MustGet("sessionId") != "member-1" || rows[0].MustGet("cwd") != "/work" {
		t.Fatal(rows)
	}
	view, err := source.Load("member-1")
	if err != nil || view == nil || len(view.Turns) != 1 || view.Title != "title" {
		t.Fatalf("snapshot %v %v", view, err)
	}
	body := string(jsoncompat.EncodeCompact(view.Turns[0]))
	if !strings.Contains(body, "original question") || !strings.Contains(body, "selected reply") || strings.Contains(body, "discarded reply") {
		t.Fatal(body)
	}
	if view, err := source.Load("member-1"); view != nil || err != nil {
		t.Fatal("unchanged file was replayed")
	}
	source.Reset("member-1")
	if view, err := source.Load("member-1"); view == nil || err != nil {
		t.Fatal("cold reopen failed")
	}
	if _, err := source.Load("../member-1"); err == nil {
		t.Fatal("accepted invalid id")
	}
}
