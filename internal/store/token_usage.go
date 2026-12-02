package store

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// rolloutUsageTailBytes bounds the live-thread read: token_count is written
// after every model response, so the newest one sits near the end.
const rolloutUsageTailBytes = 8 << 20

// RolloutTokenUsage returns the context gauge a rollout last recorded, in the
// app-server's thread/tokenUsage shape ({last:{totalTokens},
// modelContextWindow}) so model.NormalizeState renders it like a live update.
// The newest token_count wins; a compaction after it means the count no
// longer describes the context, so the result is nil.
func RolloutTokenUsage(raw []byte) *jsoncompat.Object {
	for end := len(raw); end > 0; {
		start := bytes.LastIndexByte(raw[:end], '\n') + 1
		line := raw[start:end]
		end = start - 1
		if !bytes.Contains(line, []byte(`"token_count"`)) && !bytes.Contains(line, []byte(`"compacted"`)) {
			continue
		}
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Info *struct {
					Last struct {
						TotalTokens json.Number `json:"total_tokens"`
					} `json:"last_token_usage"`
					Window json.Number `json:"model_context_window"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		if record.Type == "compacted" {
			return nil
		}
		info := record.Payload.Info
		if record.Type != "event_msg" || record.Payload.Type != "token_count" || info == nil {
			continue // rate-limit-only token_count events carry no info
		}
		if info.Last.TotalTokens == "" || info.Window == "" {
			return nil
		}
		last := jsoncompat.NewObject()
		last.Set("totalTokens", info.Last.TotalTokens)
		usage := jsoncompat.NewObject()
		usage.Set("last", last)
		usage.Set("modelContextWindow", info.Window)
		return usage
	}
	return nil
}

type rolloutUsageEntry struct {
	size     int64
	modified time.Time
	usage    *jsoncompat.Object
}

var rolloutUsageCache = struct {
	sync.Mutex
	entries map[string]rolloutUsageEntry
}{entries: map[string]rolloutUsageEntry{}}

// RolloutTokenUsageFile reads the gauge from the tail of a rollout file,
// re-reading only when its size or mtime changed.
func RolloutTokenUsageFile(path string) *jsoncompat.Object {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	rolloutUsageCache.Lock()
	cached, ok := rolloutUsageCache.entries[path]
	rolloutUsageCache.Unlock()
	if ok && cached.size == info.Size() && cached.modified.Equal(info.ModTime()) {
		return cloneUsage(cached.usage)
	}
	usage := readRolloutUsageTail(path, info.Size())
	rolloutUsageCache.Lock()
	if len(rolloutUsageCache.entries) >= 256 {
		rolloutUsageCache.entries = map[string]rolloutUsageEntry{}
	}
	rolloutUsageCache.entries[path] = rolloutUsageEntry{size: info.Size(), modified: info.ModTime(), usage: usage}
	rolloutUsageCache.Unlock()
	return cloneUsage(usage)
}

// cloneUsage hands callers their own copy: the state they store it in is mutable.
func cloneUsage(usage *jsoncompat.Object) *jsoncompat.Object {
	if usage == nil {
		return nil
	}
	cloned, _ := jsoncompat.Clone(usage).(*jsoncompat.Object)
	return cloned
}

func readRolloutUsageTail(path string, size int64) *jsoncompat.Object {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	offset := max(size-rolloutUsageTailBytes, 0)
	raw, err := io.ReadAll(io.NewSectionReader(file, offset, size-offset))
	if err != nil {
		return nil
	}
	if offset > 0 {
		// Drop the partial first line the window cut through.
		if newline := bytes.IndexByte(raw, '\n'); newline >= 0 {
			raw = raw[newline+1:]
		}
	}
	return RolloutTokenUsage(raw)
}
