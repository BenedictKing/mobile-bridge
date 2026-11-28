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
