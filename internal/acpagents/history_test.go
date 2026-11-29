package acpagents

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestAgentHistoryDetectsOwnerExitWithoutTranscriptChange(t *testing.T) {
	const childFlag = "BRIDGE_TEST_ACP_HISTORY_OWNER"
	if os.Getenv(childFlag) == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAgentHistoryDetectsOwnerExitWithoutTranscriptChange$")
	cmd.Env = append(os.Environ(), childFlag+"=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		input.Close()
		if cmd.ProcessState == nil {
			cmd.Wait()
		}
	})

	dir := t.TempDir()
	const id = "member-1"
	session := filepath.Join(dir, "sessions", id)
	if err := os.MkdirAll(session, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(session, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("agent.json", `{"sessionId":"member-1","level":"main","config":{"cwd":"/work"},"status":"running"}`)
	write("pi.jsonl", `{"type":"message","id":"u","message":{"role":"user","content":"task"}}`)
	history := NewAgentHistory([]string{"--state-dir", dir})
	tip := func(want string) {
		t.Helper()
		view, err := history.Load(id)
		if err != nil || view == nil || len(view.Turns) != 1 || view.Turns[0].MustGet("status") != want {
			t.Fatalf("wanted %s, got %+v (%v)", want, view, err)
		}
	}
	tip("interrupted")       // No owner lock.
	write("owner.lock", "{") // The native writer has claimed the file and is still writing.
	tip("inProgress")
	write("owner.lock", fmt.Sprintf(`{"pid":%d,"token":"test"}`, cmd.Process.Pid))
	history.Reset(id)
	tip("inProgress")
	input.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	tip("interrupted")
	if unchanged, err := history.Load(id); err != nil || unchanged != nil {
		t.Fatalf("stable interrupted history replayed: %v %v", unchanged, err)
	}
}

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
