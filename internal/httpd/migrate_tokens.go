package httpd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/tiktoken-go/tokenizer/codec"
)

const mainCompactionTokens = 180_000

var compactionCodec = sync.OnceValue(codec.NewO200kBase)

var errCompactionTooLong = errors.New("网关压缩转录超过 180,000 token，请回到源会话重新发起压缩")

func compactionTokenCount(text string) (int, error) {
	n, err := compactionCodec().Count(text)
	if err != nil {
		return 0, fmt.Errorf("无法计算网关压缩转录的 token 数：%w", err)
	}
	return n, nil
}

// The ledger stores the operation but not the scope. Full/latest already fit
// in the smaller wire budget. Include legacy records without an operation.
func validateCompactionSnapshot(entry *creationEntry) error {
	if entry.SourceOperation == "migrate" {
		return nil
	}
	n, err := compactionTokenCount(entry.Message)
	if n > mainCompactionTokens {
		return errCompactionTooLong
	}
	return err
}

// A token may contain just part of a UTF-8 sequence. Discard the incomplete
// bytes at each cut, not an entire code point at the opposite end.
func clipCompactionText(text string, limit int) (string, error) {
	_, pieces, err := compactionCodec().Encode(text)
	if err != nil {
		return "", fmt.Errorf("无法裁剪网关压缩转录：%w", err)
	}
	if len(pieces) <= limit {
		return text, nil
	}
	if limit < 1 {
		return "", errCompactionTooLong
	}
	left := strings.Join(pieces[:limit/2], "")
	right := strings.Join(pieces[len(pieces)-(limit-1)/2:], "")
	return strings.ToValidUTF8(left, "") + "…" + strings.ToValidUTF8(right, ""), nil
}

func (e migrationEnvelope) mainCompaction(view *jsoncompat.Object) (string, error) {
	entries, native, truncated := migrationCandidates(view, "main")
	selected := make([]bool, len(entries))
	var priority []int
	anchors := 0
	visitMigrationEntries(entries, native, "main", func(index, reserve int) {
		if index < 0 || selected[index] || len(priority) >= migrationBudgets["main"][0] {
			return
		}
		selected[index] = true
		priority = append(priority, index)
		if reserve > 0 {
			anchors++
		}
	})
	truncated = truncated || len(priority) < len(entries)
	for {
		ordered := make([]migrationEntry, 0, len(priority))
		for i, entry := range entries {
			if selected[i] {
				ordered = append(ordered, entry)
			}
		}
		// BPE merges at boundaries, and the frame changes after a cut. Only
		// the actual, fully rendered first message can authorize a send.
		message := e.render(ordered, truncated)
		n, err := compactionTokenCount(message)
		if err != nil {
			return "", err
		}
		if n <= mainCompactionTokens {
			return message, nil
		}
		excess := n - mainCompactionTokens
		if !truncated {
			warning, err := compactionTokenCount(e.texts.truncated + "\n")
			if err != nil {
				return "", err
			}
			excess += warning
			truncated = true
		}
		// Remove low-priority history in one pass before shortening the task,
		// latest exchange or pending messages. Recount only after the batch.
		for excess > 0 && len(priority) > anchors {
			last := priority[len(priority)-1]
			cost, err := compactionTokenCount(entries[last].text)
			if err != nil {
				return "", err
			}
			if cost > excess {
				// A large earlier reply can still fit almost in full when only
				// the last few tokens cross the boundary.
				entries[last].text, err = clipCompactionText(entries[last].text, cost-excess)
				if err != nil {
					return "", err
				}
			} else {
				priority = priority[:len(priority)-1]
				selected[last] = false
			}
			excess -= cost
		}
		if excess > 0 {
			if err := shortenCompactionAnchors(entries, priority, excess); err != nil {
				return "", err
			}
		}
	}
}

// Keep short anchors intact and share the remaining tokens between long ones.
func shortenCompactionAnchors(entries []migrationEntry, indexes []int, excess int) error {
	costs := make(map[int]int, len(indexes))
	budget := -excess
	for _, i := range indexes {
		cost, err := compactionTokenCount(entries[i].text)
		if err != nil {
			return err
		}
		costs[i] = cost
		budget += cost
	}
	if budget < len(indexes) {
		return errCompactionTooLong
	}
	slices.SortFunc(indexes, func(i, j int) int { return costs[i] - costs[j] })
	for pos, i := range indexes {
		share := budget / (len(indexes) - pos)
		if costs[i] > share {
			text, err := clipCompactionText(entries[i].text, share)
			if err != nil {
				return err
			}
			entries[i].text = text
		}
		budget -= min(costs[i], share)
	}
	return nil
}
