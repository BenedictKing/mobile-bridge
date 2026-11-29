package notifications

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestPolicyConcurrentWritersKeepEveryChat(t *testing.T) {
	dir := t.TempDir()
	start := make(chan struct{})
	var writers sync.WaitGroup
	for i := range 24 {
		id := fmt.Sprintf("thread-%d", i)
		writers.Go(func() {
			m := NewPolicyManager(dir)
			choices := jsoncompat.NewObject()
			choices.Set("completion", "on")
			choices.Set("requests", "off")
			<-start
			if _, err := m.Chat("local", id, choices); err != nil {
				t.Errorf("save %s: %v", id, err)
			}
		})
	}
	close(start)
	writers.Wait()
	snapshot := NewPolicyManager(dir).Snapshot()
	for i := range 24 {
		if r, c := Effective(snapshot, "local", fmt.Sprintf("thread-%d", i)); r || !c {
			t.Fatalf("lost choices for thread-%d", i)
		}
	}
}

func TestLegacyPolicyChoicesAndMalformedChats(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notification-policies.json")
	if err := os.WriteFile(path, []byte(`{"chats":{"local|old":{"requests":false,"completion":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewPolicyManager(dir)
	row, err := m.Chat("local", "old", nil)
	if err != nil || row.MustGet("requests") != "off" || row.MustGet("completion") != "on" {
		t.Fatalf("legacy choices: %v, %v", row, err)
	}
	if r, c := Effective(m.Snapshot(), "local", "old"); r || !c {
		t.Fatal("legacy overrides did not reach the effective policy")
	}
	if err := os.WriteFile(path, []byte(`{"requests":false,"chats":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	choice := jsoncompat.NewObject()
	choice.Set("requests", "inherit")
	choice.Set("completion", "on")
	if _, err := m.Chat("local", "new", choice); err != nil {
		t.Fatal(err)
	}
	if r, c := Effective(m.Snapshot(), "local", "new"); r || !c {
		t.Fatal("missing chat map lost global defaults or new choices")
	}
}

func TestDamagedSettingsAndPoliciesSurvivePartialUpdate(t *testing.T) {
	dir := t.TempDir()
	m := NewPolicyManager(dir)
	value := jsoncompat.NewObject()
	value.Set("requests", true)
	value.Set("completion", false)
	for _, tc := range []struct {
		path string
		save func() error
	}{
		{settingsPath(dir), func() error { _, err := SaveSettings(dir, value); return err }},
		{m.path(), func() error { _, err := m.Defaults(value); return err }},
	} {
		const damaged = "{} corrupt"
		if err := os.WriteFile(tc.path, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := tc.save(); err == nil {
			t.Fatalf("accepted damaged settings in %s", tc.path)
		}
		if raw, err := os.ReadFile(tc.path); err != nil || string(raw) != damaged {
			t.Fatalf("overwrote damaged file: %s, %v", tc.path, err)
		}
		if err := os.WriteFile(tc.path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := tc.save(); err != nil {
			t.Fatalf("retry after file repair: %v", err)
		}
	}
}

func TestChatPolicyPersistsChoices(t *testing.T) {
	manager := NewPolicyManager(t.TempDir())
	value := jsoncompat.NewObject()
	value.Set("requests", "off")
	value.Set("completion", "on")
	result, err := manager.Chat("local", "thread", value)
	if err != nil || result.MustGet("notifyOnCompletion") != true || result.MustGet("notifyOnRequest") != false {
		t.Fatalf("result=%v err=%v", result, err)
	}
	loaded, err := manager.Chat("local", "thread", nil)
	if err != nil || loaded.MustGet("completion") != "on" {
		t.Fatalf("loaded=%v err=%v", loaded, err)
	}
}

func TestEffectiveFollowsDefaultsUnlessOverridden(t *testing.T) {
	manager := NewPolicyManager(t.TempDir())
	if requests, completion := Effective(manager.Snapshot(), "local", "other"); !requests || completion {
		t.Fatalf("defaults requests=%v completion=%v", requests, completion)
	}
	value := jsoncompat.NewObject()
	value.Set("requests", "off")
	value.Set("completion", "inherit")
	if _, err := manager.Chat("local", "thread", value); err != nil {
		t.Fatal(err)
	}
	defaults := jsoncompat.NewObject()
	defaults.Set("requests", true)
	defaults.Set("completion", true)
	if _, err := manager.Defaults(defaults); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.Snapshot()
	if requests, completion := Effective(snapshot, "local", "thread"); requests || !completion {
		t.Fatalf("override requests=%v completion=%v", requests, completion)
	}
	if requests, completion := Effective(snapshot, "local", "other"); !requests || !completion {
		t.Fatalf("inherit requests=%v completion=%v", requests, completion)
	}
}

func writePolicyFixture(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyWatchChoicesAcrossReaders(t *testing.T) {
	dir := t.TempDir()
	writePolicyFixture(t, dir, "notification-watches.json", `[
		{"host":"remote","id":"shared","title":"Cached","cwd":"/remote"},
		{"host":"remote","id":"shared","notifyOnCompletion":true},
		{"host":"local","id":"shared","notifyOnCompletion":true},
		{"host":"local","id":"partial","notifyOnCompletion":false},
		{"host":"local","id":"inherit","notifyOnCompletion":false},
		{"host":"local","id":"booleans","notifyOnCompletion":false}
	]`)
	writePolicyFixture(t, dir, "notification-policies.json", `{
		"requests":false,"completion":true,"chats":{
			"local|partial":{"requests":"inherit"},
			"local|inherit":{"completion":"inherit"},
			"local|booleans":{"requests":false,"completion":true}
		}
	}`)
	manager := NewPolicyManager(dir)
	activity := manager.Snapshot()
	snapshot, err := NewPolicyManager(dir).ReadSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	filter := MobileFilter(snapshot)
	for _, tc := range []struct {
		host, id, requests, completion string
		wantRequests, wantCompletion   bool
	}{
		{"remote", "shared", "on", "off", true, false},
		{"local", "shared", "on", "on", true, true},
		{"other", "shared", "inherit", "inherit", false, true},
		{"local", "partial", "inherit", "off", false, false},
		{"local", "inherit", "on", "inherit", true, true},
		{"local", "booleans", "off", "on", false, true},
	} {
		t.Run(tc.host+"|"+tc.id, func(t *testing.T) {
			row, err := manager.Chat(tc.host, tc.id, nil)
			if err != nil {
				t.Fatal(err)
			}
			if row.MustGet("requests") != tc.requests || row.MustGet("completion") != tc.completion ||
				row.MustGet("notifyOnRequest") != tc.wantRequests || row.MustGet("notifyOnCompletion") != tc.wantCompletion {
				t.Errorf("chat settings = %s", jsoncompat.EncodeCompact(row))
			}
			if r, c := Effective(activity, tc.host, tc.id); r != tc.wantRequests || c != tc.wantCompletion {
				t.Errorf("activity requests=%t completion=%t", r, c)
			}
			event := &MobileEvent{Host: tc.host, ThreadID: tc.id, Kind: "request"}
			if filter(event) != tc.wantRequests {
				t.Errorf("request filter, want %t", tc.wantRequests)
			}
			event.Kind = "completion"
			if filter(event) != tc.wantCompletion {
				t.Errorf("completion filter, want %t", tc.wantCompletion)
			}
		})
	}
}

func TestSavingPolicyKeepsLegacyFallbackReadOnly(t *testing.T) {
	manager := NewPolicyManager(t.TempDir())
	const watches = `[{"host":"local","id":"old","notifyOnCompletion":true},{"host":"remote","id":"old"}]`
	writePolicyFixture(t, manager.DataDir, "notification-watches.json", watches)
	if r, c := Effective(manager.Snapshot(), "local", "old"); !r || !c {
		t.Fatal("legacy-only installation lost its watch")
	}
	if _, err := os.Stat(manager.path()); !os.IsNotExist(err) {
		t.Fatalf("policy file after read: %v", err)
	}
	policy := jsoncompat.NewObject()
	policy.Set("requests", false)
	policy.Set("completion", true)
	if _, err := manager.Defaults(policy); err != nil {
		t.Fatal(err)
	}
	policy.Set("requests", "off")
	policy.Set("completion", "inherit")
	row, err := manager.Chat("remote", "old", policy)
	if err != nil || row.MustGet("notifyOnRequest") != false || row.MustGet("notifyOnCompletion") != true {
		t.Fatalf("saved explicit choices: %v, %v", row, err)
	}
	stored, err := readNotificationObject(manager.path())
	if err != nil {
		t.Fatal(err)
	}
	chats := stored.MustGet("chats").(*jsoncompat.Object)
	if chats.Len() != 1 || chats.MustGet("remote|old") == nil {
		t.Fatalf("unexpected persisted chats: %s", jsoncompat.EncodeCompact(chats))
	}
	if raw, err := os.ReadFile(filepath.Join(manager.DataDir, "notification-watches.json")); err != nil || string(raw) != watches {
		t.Fatalf("changed legacy watches: %s, %v", raw, err)
	}
}

func TestDamagedLegacyWatchesDeferPushUntilRepair(t *testing.T) {
	push, feed, _ := mobilePushFixture(t, true)
	if _, err := push.Register(mobileRegisterBody(testDeviceID, "apns", testAPNSToken), "owner", "o"); err != nil {
		t.Fatal(err)
	}
	sender := &mobileFakeSender{}
	push.Sender(sender)
	for _, host := range []string{"local", "remote"} {
		appendMobile(t, feed, []string{host}, "thread", host, "completion", "")
	}
	manager := NewPolicyManager(push.dir)
	const filename = "notification-watches.json"
	const policy = `{"requests":true,"completion":true}`
	writePolicyFixture(t, push.dir, "notification-policies.json", policy)
	for _, damaged := range []string{
		"[] trailing", "{}", "null", "[null]", `[{"id":"thread"}]`,
		`[{"host":"local","id":"thread","notifyOnCompletion":"false"}]`,
	} {
		writePolicyFixture(t, push.dir, filename, damaged)
		if _, err := manager.ReadSnapshot(); err == nil {
			t.Fatalf("accepted damaged watches: %s", damaged)
		}
		if r, c := Effective(manager.Snapshot(), "local", "thread"); r || c {
			t.Fatal("activity enabled notifications on failed read")
		}
		update := jsoncompat.NewObject()
		update.Set("requests", false)
		update.Set("completion", false)
		if _, err := manager.Defaults(update); err == nil {
			t.Fatal("saved defaults on failed read")
		}
		update.Set("requests", "inherit")
		update.Set("completion", "inherit")
		if _, err := manager.Chat("local", "thread", update); err == nil {
			t.Fatal("saved chat on failed read")
		}
		push.drainConfigured(nil)
		key := pushDeviceKey("owner", testDeviceID, "apns")
		if push.DevicesJSON()[key].Cursor != 0 || len(sender.deliveries()) != 0 {
			t.Fatal("consumed a notification with unreadable watches")
		}
		for name, want := range map[string]string{filename: damaged, "notification-policies.json": policy} {
			if raw, err := os.ReadFile(filepath.Join(push.dir, name)); err != nil || string(raw) != want {
				t.Fatalf("changed %s on failed read: %s, %v", name, raw, err)
			}
		}
	}
	writePolicyFixture(t, push.dir, filename, `[{"host":"local","id":"thread"},{"host":"remote","id":"thread","notifyOnCompletion":true}]`)
	push.drainConfigured(nil)
	push.drainConfigured(nil)
	if got := sender.deliveries(); len(got) != 1 || got[0] != testAPNSToken[:8]+"@2" {
		t.Fatalf("deliveries after repair=%v, want remote event only", got)
	}
}
