package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestRevertedRolloutHistory(t *testing.T) {
	const owner = "00000000-0000-4000-8000-000000000001"
	const middle = "00000000-0000-4000-8000-000000000002"
	const leaf = "00000000-0000-4000-8000-000000000003"
	home := t.TempDir()
	store := NewSessionStore(home)
	write := func(dir, suffix, data string) string {
		t.Helper()
		folder := filepath.Join(home, dir)
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(folder, "rollout-2026-11-28T09-00-00-"+owner+suffix+".jsonl")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	header := func(parent string, ordinal, offset int) string {
		base := "null"
		if parent != "" {
			base = fmt.Sprintf(`{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}`, parent, ordinal, offset)
		}
		return fmt.Sprintf(`{"ordinal":%d,"type":"session_meta","payload":{"id":%q,"source":"vscode","history_mode":"paginated","history_base":%s}}`+"\n", ordinal, owner, base)
	}
	turn := func(id string, start int, failure string) string {
		return fmt.Sprintf(`{"ordinal":%d,"type":"event_msg","payload":{"type":"task_started","turn_id":%q}}
{"ordinal":%d,"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":%q}]}}
{"ordinal":%d,"type":"event_msg","payload":{"type":"task_complete","turn_id":%q,"error":%s}}
`, start, id, start+1, id, start+2, id, failure)
	}
	const active = "sessions/2026/11/28"
	original := header("", 0, 0) + turn("first", 1, "null")
	previous := header(owner, 4, len(original)) + turn("second", 5, "null")
	current := header(middle, 8, len(previous)) + turn("third", 9, `{"message":"upstream 503"}`)
	write("archived_sessions", "", original+turn("discarded", 4, "null"))
	write(active, "_"+middle, previous+turn("discarded", 8, "null"))
	path := write(active, "_"+leaf, current)
	if _, err := store.HistoryFor(owner, nil); err == nil {
		t.Fatal("unindexed lookup selected an arbitrary revision")
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("create table threads (id text, source text, rollout_path text)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("insert into threads values (?, 'vscode', ?)", owner, path); err != nil {
		t.Fatal(err)
	}
	rollout, err := store.SavedRollout(owner)
	if err != nil {
		t.Fatal(err)
	}
	history, err := rollout.History()
	if err != nil {
		t.Fatal(err)
	}
	turns := orDefault(history, "turns").Items
	if len(turns) != 3 || obj(turns[0]).MustGet("turnId") != "first" || obj(turns[1]).MustGet("turnId") != "second" ||
		obj(turns[2]).MustGet("turnId") != "third" || obj(turns[2]).MustGet("status") != "failed" ||
		obj(obj(turns[2]).MustGet("error")).MustGet("message") != "upstream 503" {
		t.Fatalf("wrong inherited turns: %s", jsoncompat.EncodeCompact(history))
	}
	limit := 2
	recent, err := store.HistoryFor(owner, &limit)
	if err != nil || len(orDefault(recent, "turns").Items) != 2 || obj(recent.MustGet("turnsPagination")).MustGet("hasLoadedOldest") != false {
		t.Fatalf("recent history: %v %v", recent, err)
	}
	offline, through, err := store.OfflineHistory(t.Context(), owner)
	if err != nil || through != "second" || len(orDefault(offline, "turns").Items) != 2 {
		t.Fatalf("offline history: %s %v", through, err)
	}
	if _, err := store.restoreRolloutPrefix(owner, path, []byte(current), int64(len(current)+len(previous))); !errors.Is(err, ErrOfflineTooLarge) {
		t.Fatalf("aggregate offline budget: %v", err)
	}
	foreign := "00000000-0000-4000-8000-000000000004"
	fork := strings.Replace(header(foreign, 8, 900), `"history_base":`, `"forked_from_id":"`+foreign+`","history_base":`, 1)
	if raw, err := store.restoreRolloutPrefix(owner, path, []byte(fork), -1); err != nil || string(raw) != fork {
		t.Fatalf("crossed fork boundary: %s %v", raw, err)
	}
	for name, input := range map[string]string{
		"cycle":         header(leaf, 8, len(previous)),
		"past EOF":      header(middle, 8, 1<<20),
		"inside record": header(middle, 8, len(previous)-2),
		"wrong ordinal": header(middle, 7, len(previous)),
		"missing":       header("00000000-0000-4000-8000-000000000004", 8, len(previous)),
		"wrong owner":   strings.Replace(current, owner, middle, 1),
	} {
		if _, err := store.restoreRolloutPrefix(owner, path, []byte(input), -1); !errors.Is(err, errRolloutBoundary) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The selected file may have moved to the archive. If it is missing
	// altogether, even a surviving original cannot replace the chosen branch.
	moved := filepath.Join(home, "archived_sessions", filepath.Base(path))
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := store.HistoryFor(owner, nil); err != nil {
		t.Fatalf("archived revision: %v", err)
	}
	if err := os.Rename(moved, filepath.Join(home, "missing")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.HistoryFor(owner, nil); err == nil {
		t.Fatal("missing indexed revision silently revived old history")
	}
}
