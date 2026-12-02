package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestRolloutTokenUsage(t *testing.T) {
	tokenCount := func(total int) string {
		return `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":` +
			jsoncompat.Num(total).String() + `},"model_context_window":828400}}}`
	}
	rateOnly := `{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}`
	quoted := `{"type":"response_item","payload":{"type":"message","content":"mentions \"token_count\" in text"}}`
	compacted := `{"type":"compacted","payload":{"message":"summary"}}`
	cases := []struct {
		name  string
		lines []string
		want  string
	}{
		{"newest wins", []string{tokenCount(100), tokenCount(27041), rateOnly, quoted}, `{"last":{"totalTokens":27041},"modelContextWindow":828400}`},
		{"compaction clears", []string{tokenCount(27041), compacted}, ``},
		{"count after compaction", []string{compacted, tokenCount(5000)}, `{"last":{"totalTokens":5000},"modelContextWindow":828400}`},
		{"none", []string{quoted}, ``},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(strings.Join(tc.lines, "\n") + "\n")
			got := RolloutTokenUsage(raw)
			if tc.want == "" {
				if got != nil {
					t.Fatalf("usage=%s", jsoncompat.EncodeCompact(got))
				}
				return
			}
			if got == nil || string(jsoncompat.EncodeCompact(got)) != tc.want {
				t.Fatalf("usage=%v want %s", got, tc.want)
			}
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if file := RolloutTokenUsageFile(path); file == nil || string(jsoncompat.EncodeCompact(file)) != tc.want {
				t.Fatalf("file usage=%v", file)
			}
		})
	}
}
