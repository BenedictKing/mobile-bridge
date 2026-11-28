package notifications

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestOutcomeLegacyTargetFormats(t *testing.T) {
	for _, tc := range []struct {
		name, topic, pendingKey, receipt string
		wantNtfy, wantBark               int
	}{
		{"known-topic-was-replaced", "replacement", `["local", "thread"]`, testNtfy + ":" + testDigest, 0, 0},
		{"bare-receipt-without-topic", "", "", testDigest, 0, 0},
		{"tagged-and-bare", "runs", `["local", "thread", "` + testBark + `"]`, testDigest, 1, 1},
		// Python json.dumps([server, key]) 默认将非 ASCII 字符转义。
		{"unicode-bark", "runs", `["local", "thread", "bark:88c8c18438b92c30349f2e8ae88b520e80ecf605763f18063a860f1069f949f2"]`, "", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			seedOutcomes(t, dir, "local", now, "turn")
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			if tc.pendingKey != "" {
				writeOutcomeFixture(t, dir, "notification-completions.json", fmt.Sprintf(`{%q:{"pending":["turn"]}}`, tc.pendingKey))
			}
			if tc.receipt != "" {
				writeOutcomeFixture(t, dir, deliveryFile, fmt.Sprintf(`{%q:{"delivered":false,"next":1}}`, tc.receipt))
			}
			calls := map[string]int{}
			pub := runTestPublisher(t, dir, func(r *http.Request) int { calls[r.URL.Path]++; return 200 })
			key := "phone-1"
			if tc.name == "unicode-bark" {
				key = "手机🔔"
			}
			writeRunNotifySettings(t, dir, map[string]any{"enabled": tc.topic != "", "server": "https://notify.invalid", "topic": tc.topic, "barkEnabled": true, "barkKey": key})
			checkPoll(t, NewOutcomeLedger(dir), now, pub)
			checkPoll(t, NewOutcomeLedger(dir), now.Add(time.Minute), pub)
			if calls["/"] != tc.wantNtfy || calls["/push"] != tc.wantBark {
				t.Fatalf("calls %v, want ntfy=%d bark=%d", calls, tc.wantNtfy, tc.wantBark)
			}
		})
	}
}

func TestOutcomePartialDeliveryThenRotate(t *testing.T) {
	for _, failed := range []string{"ntfy", "bark"} {
		t.Run(failed, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			seedOutcomes(t, dir, "local", now, "turn")
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			calls := map[string]int{}
			pub := runTestPublisher(t, dir, func(r *http.Request) int {
				var p struct {
					Topic string
					Key   string `json:"device_key"`
				}
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Fatal(err)
				}
				address, channel := p.Topic, "ntfy"
				if p.Key != "" {
					address, channel = p.Key, "bark"
				}
				calls[address]++
				if channel == failed {
					return 503
				}
				return 200
			})
			bothChannels(t, dir, "phone-1")
			checkPoll(t, NewOutcomeLedger(dir), now, pub)
			if diskRows(t, dir, outcomeFile).Len() != 1 || diskRows(t, dir, deliveryFile).Len() != 2 {
				t.Fatal("partial delivery lost outcome or receipts")
			}
			topic, key := "runs", "phone-1"
			if failed == "ntfy" {
				topic = "replacement"
			} else {
				key = "replacement"
			}
			writeRunNotifySettings(t, dir, map[string]any{"enabled": true, "server": "https://notify.invalid", "topic": topic, "barkEnabled": true, "barkKey": key})
			checkPoll(t, NewOutcomeLedger(dir), now.Add(time.Minute), pub)
			if diskRows(t, dir, outcomeFile).Len() != 0 || len(calls) != 2 || calls["runs"] != 1 || calls["phone-1"] != 1 {
				t.Fatalf("after rotation: %v", calls)
			}
		})
	}
}

func TestOutcomeUsesOriginalRecipients(t *testing.T) {
	now := time.Now()
	for _, scenario := range []string{"delivered", "bare-key", "ntfy-only-pending", "ntfy-removed", "rotated-receipt", "rotated-pending", "rotated-after-poll", "rotated-while-disabled", "known-pending-second-channel"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			seedOutcomes(t, dir, "local", now, "turn")
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			calls := map[string]int{}
			pub := runTestPublisher(t, dir, func(r *http.Request) int {
				calls[r.URL.Path]++
				if scenario == "rotated-after-poll" {
					return 503
				}
				return 200
			})
			wantNtfy, wantBark := 0, 0
			switch scenario {
			case "ntfy-only-pending", "ntfy-removed":
				writeOutcomeFixture(t, dir, "notification-completions.json", `{"[\"local\", \"thread\"]":{"pending":["turn"]}}`)
				bothChannels(t, dir, "phone-2")
				wantNtfy = 1
				if scenario == "ntfy-removed" {
					writeRunNotifySettings(t, dir, map[string]any{"barkEnabled": true, "barkKey": "new"})
					wantNtfy = 0
				}
			case "delivered", "bare-key":
				key := testNtfy + ":" + testDigest
				if scenario == "bare-key" {
					key = testDigest
				}
				writeOutcomeFixture(t, dir, deliveryFile, fmt.Sprintf(`{%q:{"delivered":true,"time":1}}`, key))
			case "rotated-receipt", "rotated-pending":
				if scenario == "rotated-receipt" {
					writeOutcomeFixture(t, dir, deliveryFile, fmt.Sprintf(`{%q:{"delivered":false,"attempts":1,"next":1}}`, testBark+":"+testDigest))
				} else {
					writeOutcomeFixture(t, dir, "notification-completions.json", fmt.Sprintf(`{%q:{"pending":["turn"]}}`, `["local", "thread", "`+testBark+`"]`))
				}
				bothChannels(t, dir, "phone-2")
			case "rotated-after-poll", "rotated-while-disabled":
				if scenario == "rotated-while-disabled" {
					writeRunNotifySettings(t, dir, map[string]any{"enabled": false, "server": "https://notify.invalid", "topic": "runs"})
				} else {
					wantNtfy = 1
				}
				checkPoll(t, NewOutcomeLedger(dir), now, pub)
				if diskRows(t, dir, outcomeFile).Len() != 1 {
					t.Fatal("missing pending outcome before replacement")
				}
				writeRunNotifySettings(t, dir, map[string]any{"enabled": true, "topic": "new", "barkEnabled": true, "barkKey": "new"})
			case "known-pending-second-channel":
				bothChannels(t, dir, "phone-1")
				writeOutcomeFixture(t, dir, deliveryFile, fmt.Sprintf(`{%q:{"delivered":true}}`, testNtfy+":"+testDigest))
				writeOutcomeFixture(t, dir, "notification-completions.json", fmt.Sprintf(`{%q:{"pending":["turn"]}}`, `["local", "thread", "`+testBark+`"]`))
				wantBark = 1
			}
			checkPoll(t, NewOutcomeLedger(dir), now.Add(time.Hour), pub)
			if scenario == "ntfy-removed" {
				checkPoll(t, NewOutcomeLedger(dir), now.Add(outcomeRetention+time.Hour), pub)
			}
			if diskRows(t, dir, outcomeFile).Len() != 0 || calls["/"] != wantNtfy || calls["/push"] != wantBark {
				t.Fatalf("unexpected pending facts or calls %v", calls)
			}
		})
	}
}

func TestOutcomeRechecksPolicyAndRecipientDuringDelivery(t *testing.T) {
	for _, change := range []string{"off", "new-key", "damaged"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			seedOutcomes(t, dir, "local", now, "turn")
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			calls := 0
			pub := runTestPublisher(t, dir, func(r *http.Request) int {
				calls++
				if calls == 1 {
					switch change {
					case "off":
						writeOutcomeFixture(t, dir, testPolicies, `{"completion":false}`)
					case "new-key":
						bothChannels(t, dir, "phone-2")
					case "damaged":
						writeOutcomeFixture(t, dir, testPolicies, "{")
					}
				}
				return 200
			})
			bothChannels(t, dir, "phone-1")
			l := NewOutcomeLedger(dir)
			err := l.reconcile(context.Background(), now, pub)
			if calls != 1 || (err != nil) != (change == "damaged") {
				t.Fatalf("calls %d, error %v", calls, err)
			}
			want := 1
			if change == "damaged" {
				writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
				want++
			}
			checkPoll(t, NewOutcomeLedger(dir), now.Add(time.Minute), pub)
			if calls != want || diskRows(t, dir, outcomeFile).Len() != 0 {
				t.Fatalf("after restart: calls %d, want %d", calls, want)
			}
		})
	}
}

func TestOutcomeSaveRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		restart    bool
	}{
		{"receipt-before-next-target", deliveryFile, false},
		{"cleanup-after-receipts", outcomeFile, false},
		{"restart-before-cleanup", outcomeFile, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			seedOutcomes(t, dir, "local", now, "turn")
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			writeOutcomeFixture(t, dir, deliveryFile, `{"unrelated":1}`)
			blocked := filepath.Join(dir, tc.file)
			original := filepath.Join(dir, "original")
			calls := map[string]int{}
			pub := runTestPublisher(t, dir, func(r *http.Request) int {
				calls[r.URL.Path]++
				if r.URL.Path == "/" && calls["/"] == 1 {
					// 在请求已发出且旧文件已读取之后阻断保存。
					if err := os.Rename(blocked, original); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(blocked, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if r.URL.Path == "/push" {
					if objectOf(diskRows(t, dir, deliveryFile).MustGet(testNtfy+":"+testDigest)).MustGet("delivered") != true {
						t.Fatal("started second target before persisting first receipt")
					}
				}
				return 200
			})
			bothChannels(t, dir, "phone-1")
			l := NewOutcomeLedger(dir)
			for range 2 {
				if err := l.reconcile(context.Background(), now, pub); err == nil {
					t.Fatal("missing save error")
				}
				if calls["/"] != 1 || (tc.file == deliveryFile && calls["/push"] != 0) {
					t.Fatalf("request during failed save %v", calls)
				}
			}
			if err := os.Remove(blocked); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(original, blocked); err != nil {
				t.Fatal(err)
			}
			if tc.file == deliveryFile {
				// 原地写入可能只留下半个 JSON，同一进程仍有完整的待存回执。
				writeOutcomeFixture(t, dir, deliveryFile, `{"unrelated":`)
			}
			if tc.restart {
				l = NewOutcomeLedger(dir)
			} else {
				// 存储恢复后直接关停，不能等下轮 poll，也不能为补存而发送。
				ctx, stop := context.WithCancel(context.Background())
				stop()
				before := calls["/"] + calls["/push"]
				<-l.StartPublisher(ctx, time.Hour, pub)
				if calls["/"]+calls["/push"] != before {
					t.Fatal("shutdown started another delivery")
				}
				l = NewOutcomeLedger(dir)
			}
			checkPoll(t, l, now, pub)
			checkPoll(t, NewOutcomeLedger(dir), now, pub)
			if diskRows(t, dir, outcomeFile).Len() != 0 || diskRows(t, dir, deliveryFile).Len() != 3 || calls["/"] != 1 || calls["/push"] != 1 {
				t.Fatalf("after recovery: calls %v", calls)
			}
		})
	}
}

func TestOutcomeWorkerStopBeforeNextRequest(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	seedOutcomes(t, dir, "local", now, "first", "other")
	writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	pub := runTestPublisher(t, dir, func(*http.Request) int {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return 200
	})
	bothChannels(t, dir, "phone-1")
	ctx, cancel := context.WithCancel(context.Background())
	done := NewOutcomeLedger(dir).StartPublisher(ctx, time.Hour, pub)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		cancel()
		close(release)
		t.Fatal("startup did not attempt delivery")
	}
	cancel()
	close(release)
	<-done
	if calls.Load() != 1 || diskRows(t, dir, deliveryFile).Len() != 1 {
		t.Fatalf("stop: got %d calls", calls.Load())
	}
	bothChannels(t, dir, "replacement")
	checkPoll(t, NewOutcomeLedger(dir), now, pub)
	if calls.Load() != 2 || diskRows(t, dir, outcomeFile).Len() != 0 {
		t.Fatalf("restart: got %d calls", calls.Load())
	}
}
