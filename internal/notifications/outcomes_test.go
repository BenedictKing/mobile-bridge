package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const (
	testNtfy     = "ntfy:f7ecaa1705b70603beb164a29063161fc37a33d313555aa24e28661654623a3e"
	testBark     = "bark:f24802f4cb67d241dfcc842c2d48600aea97bb035b3ebb16054d4724eea6697d"
	testDigest   = "69ad3c853a80d6c6b4bf09314f35a6819277a74622974bbbf4b65edfc5977cfb"
	testPolicies = "notification-policies.json"
)

func writeOutcomeFixture(t *testing.T, dir, name, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func outcomeKey(host, id, event string) string {
	return string(jsoncompat.EncodePythonDefaultASCII(&jsoncompat.Array{Items: []any{"completion", host, id, event}}))
}

func seedOutcomes(t *testing.T, dir, host string, at time.Time, events ...string) {
	t.Helper()
	rows := map[string]any{}
	for _, event := range events {
		rows[outcomeKey(host, "thread", event)] = map[string]any{"kind": "completion", "host": host, "id": "thread", "event": event,
			"title": "Private project", "at": json.Number(fmt.Sprintf("%d.%09d", at.Unix(), at.Nanosecond()))}
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	writeOutcomeFixture(t, dir, outcomeFile, string(raw))
}

func checkPoll(t *testing.T, l *OutcomeLedger, now time.Time, pub *Publisher) {
	t.Helper()
	if err := l.reconcile(context.Background(), now, pub); err != nil {
		t.Fatal(err)
	}
}

func diskRows(t *testing.T, dir, name string) *jsoncompat.Object {
	t.Helper()
	rows, err := readNotificationObject(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func bothChannels(t *testing.T, dir, barkKey string) {
	t.Helper()
	writeRunNotifySettings(t, dir, map[string]any{"enabled": true, "server": "https://notify.invalid", "topic": "runs",
		"barkEnabled": true, "barkKey": barkKey, "clickBase": "https://chat.invalid/path/"})
}

func TestOutcomePolicyAndRetention(t *testing.T) {
	now := time.Unix(1700000000, 500000000)
	cutoff := now.Add(-outcomeRetention)
	for _, tc := range []struct {
		name, policy string
		at           time.Time
		want         int
	}{
		{"default", "", now, 0}, {"off", `{"completion":true,"chats":{"local|thread":{"completion":"off"}}}`, now, 0},
		{"chat-on", `{"chats":{"local|thread":{"completion":"on"}}}`, now, 1},
		{"inherit", `{"completion":true,"chats":{"local|thread":{"completion":"inherit"}}}`, cutoff, 1},
		{"expired", `{"completion":true}`, cutoff.Add(-time.Millisecond), 0},
		{"other-host", `{"chats":{"remote|thread":{"completion":"on"}}}`, now, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			seedOutcomes(t, dir, "local", tc.at, "turn")
			if tc.policy != "" {
				writeOutcomeFixture(t, dir, testPolicies, tc.policy)
			}
			calls := 0
			pub := runTestPublisher(t, dir, func(*http.Request) int { calls++; return 200 })
			checkPoll(t, NewOutcomeLedger(dir), now, pub)
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			checkPoll(t, NewOutcomeLedger(dir), now, pub)
			if calls != tc.want || diskRows(t, dir, outcomeFile).Len() != 0 {
				t.Fatalf("calls=%d, want %d and no pending outcome", calls, tc.want)
			}
		})
	}
}

func TestOutcomeMessageAndLegacyIdentity(t *testing.T) {
	const host = "ssh 用户@host:22"
	const digest = "9c99df162ba4b61607c416d23ca634cf96c983d5699d4d96d99eb0bea1aad952"
	for _, include := range []bool{false, true} {
		t.Run(fmt.Sprint(include), func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			seedOutcomes(t, dir, host, now, "turn-轮")
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			base := "https://chat.invalid/gw"
			if include {
				base = "https://fallback.invalid"
			}
			calls := 0
			pub := runTestPublisher(t, dir, func(r *http.Request) int {
				calls++
				var p map[string]any
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Fatal(err)
				}
				bodyKey, clickKey := "message", "click"
				if r.URL.Path == "/push" {
					bodyKey, clickKey = "body", "url"
				}
				wantBody := "有 1 次运行已完成，请打开聊天查看。"
				if include {
					wantBody = "Private project\n" + wantBody
				}
				if p["title"] != "Codex 运行已完成" || p[bodyKey] != wantBody || p[clickKey] != base+"/#thread~ssh%20%E7%94%A8%E6%88%B7%40host%3A22" {
					t.Fatalf("unexpected payload %v", p)
				}
				return 200
			})
			config := map[string]any{"enabled": true, "server": "https://notify.invalid", "topic": "runs", "barkEnabled": true, "barkKey": "phone-1", "includeTitle": include}
			if !include {
				config["clickBase"] = base + "/"
			}
			writeRunNotifySettings(t, dir, config)
			l := NewOutcomeLedger(dir)
			l.FallbackBase = func() string { return "https://fallback.invalid" }
			checkPoll(t, l, now, pub)
			rows := diskRows(t, dir, deliveryFile)
			if calls != 2 || rows.Len() != 2 || rows.MustGet(testBark+":"+digest) == nil || rows.MustGet(testNtfy+":"+digest) == nil {
				t.Fatalf("deliveries %v, calls %d", rows.Keys(), calls)
			}
		})
	}
}

func TestOutcomePartialDeliveryAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1700000000, 250000000)
	seedOutcomes(t, dir, "local", now, "turn")
	writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
	// 异类行使用同一会话与事件的 Python request digest。
	const requestKey = testNtfy + ":573c952466425865f061f3e10872d3fbc8ccf4087f43356eb1f70fe27ad5b0db"
	writeOutcomeFixture(t, dir, deliveryFile, fmt.Sprintf(`{%q:{"custom":"keep","delivered":true},"other":null}`, requestKey))
	calls := map[string]int{}
	pub := runTestPublisher(t, dir, func(r *http.Request) int {
		path := r.URL.Path
		calls[path]++
		if path == "/push" && calls[path] == 1 {
			return 503
		}
		return 200
	})
	bothChannels(t, dir, "phone-1")
	checkPoll(t, NewOutcomeLedger(dir), now, pub)
	if diskRows(t, dir, outcomeFile).Len() != 1 {
		t.Fatal("partial success removed fact")
	}
	rows := diskRows(t, dir, deliveryFile)
	receipt := objectOf(rows.MustGet(testBark + ":" + testDigest))
	if receipt == nil || receipt.MustGet("attempts") != json.Number("1") || seconds(receipt.MustGet("next")) != 1700000010.25 {
		t.Fatalf("wrong retry: %v", receipt)
	}
	checkPoll(t, NewOutcomeLedger(dir), now.Add(9999*time.Millisecond), pub)
	if calls["/push"] != 1 {
		t.Fatal("early retry")
	}
	checkPoll(t, NewOutcomeLedger(dir), now.Add(10*time.Second), pub)
	checkPoll(t, NewOutcomeLedger(dir), now.Add(time.Hour), pub)
	rows = diskRows(t, dir, deliveryFile)
	if calls["/push"] != 2 || calls["/"] != 1 || diskRows(t, dir, outcomeFile).Len() != 0 || rows.Len() != 4 || objectOf(rows.MustGet(requestKey)).MustGet("custom") != "keep" {
		t.Fatalf("calls %v, rows %v", calls, rows.Keys())
	}
}

func TestOutcomeIdleAndDisabledChannels(t *testing.T) {
	for _, state := range []string{"missing", "empty", "no-channels", "deferred"} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			pub := runTestPublisher(t, dir, func(*http.Request) int { t.Fatal("idle request"); return 500 })
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			switch state {
			case "empty":
				writeOutcomeFixture(t, dir, outcomeFile, "{ }\n")
			case "no-channels":
				seedOutcomes(t, dir, "local", now, "turn")
				writeRunNotifySettings(t, dir, map[string]any{})
				checkPoll(t, NewOutcomeLedger(dir), now, pub)
				bothChannels(t, dir, "new-phone")
			case "deferred":
				seedOutcomes(t, dir, "local", now, "turn")
				writeOutcomeFixture(t, dir, deliveryFile, fmt.Sprintf(`{%q:{"delivered":false,"attempts":2,"next":%d}}`, testNtfy+":"+testDigest, now.Unix()+600))
				checkPoll(t, NewOutcomeLedger(dir), now, pub) // 首轮持久化目标。
			}
			paths := []string{filepath.Join(dir, outcomeFile), filepath.Join(dir, deliveryFile)}
			stamp := time.Unix(12345, 0)
			exists := map[string]bool{}
			for _, path := range paths {
				if _, err := os.Stat(path); err == nil {
					exists[path] = true
					if err := os.Chtimes(path, stamp, stamp); err != nil {
						t.Fatal(err)
					}
				}
			}
			for range 2 {
				checkPoll(t, NewOutcomeLedger(dir), now, pub)
			}
			for _, path := range paths {
				info, err := os.Stat(path)
				if !exists[path] && errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil || !exists[path] || !info.ModTime().Equal(stamp) {
					t.Fatalf("idle write: %s, %v", path, err)
				}
			}
		})
	}
}

func TestOutcomeDamagedFileRecovery(t *testing.T) {
	for _, name := range []string{outcomeFile, deliveryFile, "notifications.json", testPolicies, "notification-completions.json"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			seedOutcomes(t, dir, "local", now, "turn")
			writeOutcomeFixture(t, dir, testPolicies, `{"completion":true}`)
			calls := 0
			pub := runTestPublisher(t, dir, func(*http.Request) int { calls++; return 200 })
			path := filepath.Join(dir, name)
			good, err := os.ReadFile(path)
			if errors.Is(err, os.ErrNotExist) {
				good = []byte("{}")
			} else if err != nil {
				t.Fatal(err)
			}
			l := NewOutcomeLedger(dir)
			damaged := []string{"{} garbage", "[]", "null"}
			if name == outcomeFile {
				damaged = append(damaged, `{"row":null}`)
			}
			for _, bad := range damaged {
				writeOutcomeFixture(t, dir, name, bad)
				if err := l.reconcile(context.Background(), now, pub); err == nil {
					t.Fatal("accepted damaged " + name)
				}
				raw, err := os.ReadFile(path)
				if err != nil || string(raw) != bad || calls != 0 {
					t.Fatalf("after bad file: %q, %v, calls %d", raw, err, calls)
				}
				if name != outcomeFile && diskRows(t, dir, outcomeFile).Len() != 1 {
					t.Fatal("lost pending fact")
				}
			}
			writeOutcomeFixture(t, dir, name, string(good))
			checkPoll(t, l, now, pub)
			if calls != 1 {
				t.Fatalf("recovery calls %d", calls)
			}
		})
	}
}
