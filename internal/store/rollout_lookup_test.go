package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnindexedRolloutChecksSavedIdentity(t *testing.T) {
	const id = "12345678-abcd-48ab-9234-123456789abc"
	home := t.TempDir()
	st := NewSessionStore(home)
	dir := filepath.Join(home, "sessions", "2026", "11", "28")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-11-28T00-00-00-"+id+".jsonl")
	write := func(identity, originator, source string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"`+identity+`","source":`+source+`,"cwd":"/work","originator":"`+originator+`"}}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(id, "codex-tui", `"vscode"`)
	history, err := st.HistoryFor(id, nil)
	if err != nil || history.MustGet("cwd") != "/work" {
		t.Fatalf("history %v %v", history, err)
	}
	rollout, err := st.SavedRollout(id)
	if err != nil || !rollout.TerminalCLI() {
		t.Fatalf("lost terminal CLI metadata without an index: %v", err)
	}
	write(id, "", `"cli"`)
	rollout, err = st.SavedRollout(id)
	if err != nil || !rollout.TerminalCLI() {
		t.Fatalf("legacy terminal CLI source not recognized: %v", err)
	}
	write(id, "Codex Desktop", `"exec"`)
	rollout, err = st.SavedRollout(id)
	if err != nil || rollout.TerminalCLI() {
		t.Fatalf("transport source overrode desktop originator: %v", err)
	}
	write("different", "codex-tui", `"cli"`)
	if _, err := st.HistoryFor(id, nil); err == nil {
		t.Fatal("accepted wrong session header")
	}
	write(id, "Codex Desktop", `{"subagent":"review"}`)
	if _, err := st.HistoryFor(id, nil); err == nil {
		t.Fatal("accepted subagent as user chat")
	}
}

func TestHistoryFindsRowInOlderIndex(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "sessions", "fixture.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"state_1.sqlite", "state_5.sqlite"} {
		file := filepath.Join(home, name)
		db, err := sql.Open("sqlite", file)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec("create table threads (id text, cwd text, originator text, rollout_path text)")
		if err == nil && name == "state_1.sqlite" {
			_, err = db.Exec("insert into threads values (?,?,?,?)", "old-thread", "/work", "Codex Desktop", path)
		}
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		if name == "state_1.sqlite" {
			past := time.Now().Add(-time.Hour)
			if err := os.Chtimes(file, past, past); err != nil {
				t.Fatal(err)
			}
		}
	}
	history, err := NewSessionStore(home).HistoryFor("old-thread", nil)
	if err != nil || history.MustGet("cwd") != "/work" {
		t.Fatalf("older index: %v %v", history, err)
	}
}

func TestArchiveFilterWithoutArchiveColumn(t *testing.T) {
	home := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(home, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE threads(id TEXT, updated_at INTEGER); INSERT INTO threads VALUES ('active',1)`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, archived := range []bool{true, false} {
		rows, err := NewSessionStore(home).List("", 20, 0, archived)
		if err != nil || len(rows) != 1-boolInt(archived) {
			t.Fatalf("archived=%v: %v %v", archived, rows, err)
		}
	}
}
