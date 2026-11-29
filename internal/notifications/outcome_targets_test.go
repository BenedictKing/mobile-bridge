package notifications

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestOutcomeDefersDamagedHistory(t *testing.T) {
	const pendingFile = "notification-completions.json"
	const pending = `{"pending":["turn"]}`
	const delivered = `{"delivered":true}`
	const goodPending = `["local", "thread", "` + testBark + `"]`
	const goodReceipt = testBark + ":" + testDigest
	for _, tc := range []struct {
		name, file, badKey, badValue, repairedKey, repairedValue string
		chatWide                                                 bool
	}{
		{"receipt-target", deliveryFile, "ntfy:broken:" + testDigest, delivered, goodReceipt, delivered, false},
		{"pending-target", pendingFile, `["local", "thread", "ntfy:broken"]`, pending, goodPending, pending, false},
		{"pending-list", pendingFile, goodPending, `{"pending":"turn"}`, goodPending, pending, true},
		{"receipt-value", deliveryFile, goodReceipt, "null", goodReceipt, delivered, false},
		{"truncated-pending-key", pendingFile, `["local", "thread",`, pending, goodPending, pending, false},
		{"bad-pending-item", pendingFile, goodPending, `{"pending":[null]}`, goodPending, pending, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Unix(1700000000, 0)
			key := outcomeKey("local", "thread", "turn")
			sibling := outcomeKey("local", "thread", "sibling")
			seedOutcomes(t, dir, "local", now, "turn", "sibling", "bound")
			rows := diskRows(t, dir, outcomeFile)
			original := jsoncompat.EncodeCompact(rows.MustGet(key))
			bound := objectOf(rows.MustGet(outcomeKey("local", "thread", "bound")))
			bound.Set("targets", &jsoncompat.Array{Items: []any{testNtfy}})
			for _, chat := range [][2]string{{"remote", "thread"}, {"local", "other"}} {
				row := objectOf(jsoncompat.Clone(rows.MustGet(key)))
				row.Set("host", chat[0])
				row.Set("id", chat[1])
				rows.Set(outcomeKey(chat[0], chat[1], "turn"), row)
			}
			ledger := NewOutcomeLedger(dir)
			if err := ledger.write(outcomeFile, rows); err != nil {
				t.Fatal(err)
			}
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			writeOutcomeFixture(t, dir, tc.file, fmt.Sprintf(`{%q:%s}`, tc.badKey, tc.badValue))
			calls := map[string]int{}
			pub := runTestPublisher(t, dir, func(r *http.Request) int { calls[r.URL.Path]++; return 200 })
			bothChannels(t, dir, "replacement")

			// 另一主机与另一会话各走两通道。已绑定事件只走原来的 ntfy。
			wantNtfy, wantBark, wantPending := 4, 3, 1
			if tc.chatWide {
				wantNtfy, wantBark, wantPending = 3, 2, 2
			}
			for range 2 {
				checkPoll(t, ledger, now, pub)
				rows = diskRows(t, dir, outcomeFile)
				_, siblingPending := rows.Get(sibling)
				if !bytes.Equal(jsoncompat.EncodeCompact(rows.MustGet(key)), original) || siblingPending != tc.chatWide ||
					rows.Len() != wantPending || calls["/"] != wantNtfy || calls["/push"] != wantBark {
					t.Fatal("受影响事件应保持原记录，无关聊天、轮次及已绑定事件应独立投递")
				}
				if siblingPending {
					if _, bound := objectOf(rows.MustGet(sibling)).Get("targets"); bound {
						t.Fatal("待发轮次不明时不应绑定同聊天的其他轮次")
					}
				}
				ledger = NewOutcomeLedger(dir)
			}

			// 恢复原 Bark 地址与历史文件，保留其他事件在对账期间新增的回执。
			bothChannels(t, dir, "phone-1")
			repaired := diskRows(t, dir, tc.file)
			repaired.Delete(tc.badKey)
			value, err := jsoncompat.Unmarshal([]byte(tc.repairedValue))
			if err != nil {
				t.Fatal(err)
			}
			repaired.Set(tc.repairedKey, value)
			if err := ledger.write(tc.file, repaired); err != nil {
				t.Fatal(err)
			}
			if tc.file == pendingFile && !tc.chatWide {
				wantBark++
			}
			if tc.chatWide {
				wantNtfy++
				wantBark += 2
			}
			checkPoll(t, ledger, now.Add(time.Minute), pub)
			checkPoll(t, NewOutcomeLedger(dir), now.Add(time.Hour), pub)
			if diskRows(t, dir, outcomeFile).Len() != 0 || calls["/"] != wantNtfy || calls["/push"] != wantBark {
				t.Fatalf("修复后剩余事件=%d，ntfy 请求=%d（预期 %d），Bark 请求=%d（预期 %d）",
					diskRows(t, dir, outcomeFile).Len(), calls["/"], wantNtfy, calls["/push"], wantBark)
			}
		})
	}
}

func TestOutcomeDamagedHistoryRetention(t *testing.T) {
	dir := t.TempDir()
	at := time.Unix(1700000000, 0)
	key := outcomeKey("local", "thread", "turn")
	seedOutcomes(t, dir, "local", at, "turn")
	writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
	// 同一事件还有有效目标，这不足以提前绑定部分目标。
	writeOutcomeFixture(t, dir, deliveryFile, fmt.Sprintf(`{%q:{"delivered":false}}`, testNtfy+":"+testDigest))
	writeOutcomeFixture(t, dir, "notification-completions.json", `{"[\"local\",\"thread\",\"bark:broken\"]":{"pending":["turn"]}}`)
	pub := runTestPublisher(t, dir, func(*http.Request) int { t.Fatal("不应投递"); return 500 })
	original := jsoncompat.EncodeCompact(diskRows(t, dir, outcomeFile).MustGet(key))
	deadline := at.Add(outcomeRetention)
	checkPoll(t, NewOutcomeLedger(dir), deadline, pub)
	if !bytes.Equal(jsoncompat.EncodeCompact(diskRows(t, dir, outcomeFile).MustGet(key)), original) {
		t.Fatal("在有效期边界应保留原事件及时间")
	}
	checkPoll(t, NewOutcomeLedger(dir), deadline.Add(time.Second), pub)
	if diskRows(t, dir, outcomeFile).Len() != 0 {
		t.Fatal("未修复的事件到期后应清理")
	}
}
