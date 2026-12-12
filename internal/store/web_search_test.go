package store

import (
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
	"github.com/BenedictKing/mobile-bridge/internal/timeline"
)

func TestWebSearchHistoryMatchesLivePreview(t *testing.T) {
	url := "https://github.com/openai/tiktoken/" + strings.Repeat("long-path/", 20)
	native := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"WebSearch","id":"ws_1","query":"` + url + `","action":{"type":"open_page","url":"` + url + `"}}}}`
	response := `{"type":"response_item","payload":{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"open_page","url":"` + url + `"}}}`
	for _, pair := range [][]string{{native, response}, {response, native}, {native}, {response}} {
		items := historyTurnItems(t, pair)
		if len(items.Items) != 1 {
			t.Fatalf("expected one search, got %d", len(items.Items))
		}
		item := obj(items.Items[0])
		if len(pair) == 2 && (item.MustGet("status") != "completed" || item.MustGet("query") != url) {
			t.Fatal("lost paired event fields")
		}
		row := model.NormalizeItem(item)
		if row.MustGet("kind") != "webSearch" || row.MustGet("role") != "activity" || row.MustGet("title") != "打开网页" || row.MustGet("text") != url {
			t.Fatalf("unexpected web search: %s", jsoncompat.EncodeCompact(row))
		}
	}
	raw := linesToRollout([]string{native, response,
		`{"type":"response_item","payload":{"type":"web_search_call","id":"ws_2","action":{"type":"search","query":"a","queries":["a","b"]}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"WebSearch","id":"ws_3","action":{"type":"find_in_page","pattern":"tokens","url":"https://example.org"}}}}`,
	})
	view := model.NormalizeState(History("thread", sampleChangeMeta(), raw, nil), true)
	view.Set("sequence", jsoncompat.Num(1))
	projection := timeline.New(func() string { return "epoch" })
	projection.Update(view)
	rows := projection.Page(10, "").MustGet("rows").(*jsoncompat.Array).Items
	if len(rows) != 3 || obj(rows[0]).MustGet("text") != url[:180] || obj(rows[0]).MustGet("truncated") != true ||
		obj(rows[1]).MustGet("text") != "a\nb" || obj(rows[2]).MustGet("text") != "tokens\nhttps://example.org" {
		t.Fatalf("bad web search previews: %s", jsoncompat.EncodeCompact(view))
	}
}
