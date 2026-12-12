package model

import "testing"

func TestWebSearchActions(t *testing.T) {
	for _, tc := range []struct{ raw, title, text string }{
		{`{"type":"webSearch","query":"only query"}`, "网页搜索", "only query"},
		{`{"type":"webSearch","query":"a, b","action":{"type":"search","query":"a","queries":["a","b"]}}`, "网页搜索", "a\nb"},
		{`{"type":"webSearch","action":{"type":"openPage","url":"https://example.org/"}}`, "打开网页", "https://example.org/"},
		{`{"type":"webSearch","action":{"type":"findInPage","pattern":"tokens","url":"https://example.org/"}}`, "页内查找", "tokens\nhttps://example.org/"},
		{`{"type":"webSearch","id":"ws_123","action":null}`, "网页搜索", ""},
	} {
		row := NormalizeItem(normalizeFixture(t, tc.raw))
		if row.MustGet("title") != tc.title || row.MustGet("text") != tc.text {
			t.Errorf("%s: got %q %q", tc.raw, row.MustGet("title"), row.MustGet("text"))
		}
	}
}
