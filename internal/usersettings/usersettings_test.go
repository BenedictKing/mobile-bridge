package usersettings

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func worktree(enabled bool, base string) *jsoncompat.Object {
	object := jsoncompat.NewObject()
	object.Set("enabled", enabled)
	object.Set("base", base)
	return object
}

func encoded(value any) string { return string(jsoncompat.EncodePythonIndent2(value)) }

func savedFlag(t *testing.T, public *jsoncompat.Object, item string) bool {
	t.Helper()
	saved, ok := public.MustGet("saved").(*jsoncompat.Object)
	if !ok {
		t.Fatalf("public view has no saved map: %s", encoded(public))
	}
	flag, ok := saved.MustGet(item).(bool)
	if !ok {
		t.Fatalf("saved map has no %s flag: %s", item, encoded(saved))
	}
	return flag
}

func TestNothingIsSavedUntilFirstSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-settings.json")
	public := New(path).Public()
	if public.MustGet("defaultCompact") != DefaultCompact || savedFlag(t, public, "defaultCompact") {
		t.Fatalf("fresh default compaction wrong: %s", encoded(public))
	}
	if encoded(public.MustGet("newChatWorktree")) != encoded(worktree(false, DefaultWorktreeBase)) || savedFlag(t, public, "newChatWorktree") {
		t.Fatalf("fresh worktree default wrong: %s", encoded(public))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("reading a fresh gateway must not create the file")
	}

	// An empty or unknown-only form is a no-op: it neither creates the file
	// nor marks an item as saved, which would stop clients from adopting a
	// legacy browser value.
	if _, err := New(path).Update(jsonObject(t, `{"unknown":"ignored"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("empty update must not create the file")
	}
}

func TestDefaultCompactSavesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-settings.json")
	settings := New(path)
	updated, err := settings.Update(jsonObject(t, `{"defaultCompact":"gateway-full","unknown":"ignored"}`))
	if err != nil {
		t.Fatal(err)
	}
	if updated.MustGet("defaultCompact") != "gateway-full" || !savedFlag(t, updated, "defaultCompact") {
		t.Fatalf("update result wrong: %s", encoded(updated))
	}
	// The file holds only what was saved: no worktree default yet.
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "{\n  \"defaultCompact\": \"gateway-full\"\n}\n" {
		t.Fatalf("stored file=%q err=%v", raw, err)
	}

	// A fresh instance reads the persisted file: the write really landed.
	reloaded := New(path)
	public := reloaded.Public()
	if public.MustGet("defaultCompact") != "gateway-full" || !savedFlag(t, public, "defaultCompact") {
		t.Fatalf("persistence lost across instances: %s", encoded(public))
	}
	if savedFlag(t, public, "newChatWorktree") {
		t.Fatalf("unsaved item must stay unsaved after reload: %s", encoded(public))
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stored file mode=%v err=%v", info.Mode(), err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("tmp file left behind after rename")
	}

	// Saving the default level explicitly still counts as saved.
	if _, err := reloaded.Update(jsonObject(t, `{"defaultCompact":"main"}`)); err != nil {
		t.Fatal(err)
	}
	if saved := New(path).Public(); saved.MustGet("defaultCompact") != "main" || !savedFlag(t, saved, "defaultCompact") {
		t.Fatalf("explicit default not persisted: %s", encoded(saved))
	}
}

func TestWorktreeDefaultSavesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-settings.json")
	settings := New(path)
	updated, err := settings.Update(jsonObject(t, `{"newChatWorktree":{"enabled":true,"base":"head"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if encoded(updated.MustGet("newChatWorktree")) != encoded(worktree(true, "head")) || !savedFlag(t, updated, "newChatWorktree") {
		t.Fatalf("update result wrong: %s", encoded(updated))
	}
	// Only the worktree default was saved, so the compaction level stays
	// unsaved and a legacy browser value can still be adopted.
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "{\n  \"newChatWorktree\": {\n    \"enabled\": true,\n    \"base\": \"head\"\n  }\n}\n" {
		t.Fatalf("stored file=%q err=%v", raw, err)
	}
	if savedFlag(t, updated, "defaultCompact") {
		t.Fatalf("compaction level must stay unsaved: %s", encoded(updated))
	}

	// A partial form keeps the other field.
	if _, err := settings.Update(jsonObject(t, `{"newChatWorktree":{"enabled":false}}`)); err != nil {
		t.Fatal(err)
	}
	if choice := New(path).Public().MustGet("newChatWorktree"); encoded(choice) != encoded(worktree(false, "head")) {
		t.Fatalf("partial update lost the base: %s", encoded(choice))
	}

	// Both items saved: the file lists them in a fixed order.
	if _, err := settings.Update(jsonObject(t, `{"defaultCompact":"full"}`)); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "{\n  \"defaultCompact\": \"full\",\n  \"newChatWorktree\": {\n    \"enabled\": false,\n    \"base\": \"head\"\n  }\n}\n" {
		t.Fatalf("stored file=%q err=%v", raw, err)
	}
	public := New(path).Public()
	if public.MustGet("defaultCompact") != "full" || encoded(public.MustGet("newChatWorktree")) != encoded(worktree(false, "head")) {
		t.Fatalf("persistence lost across instances: %s", encoded(public))
	}
}

// Native "latest" was retired: a file or form that still carries it keeps a
// saved native level, rewritten as "main".
func TestRetiredNativeLatestBecomesMain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-settings.json")
	if err := os.WriteFile(path, []byte(`{"defaultCompact":"latest"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := New(path)
	if public := settings.Public(); public.MustGet("defaultCompact") != "main" || !savedFlag(t, public, "defaultCompact") {
		t.Fatalf("stored latest must load as saved main: %s", encoded(public))
	}
	updated, err := settings.Update(jsonObject(t, `{"defaultCompact":"latest"}`))
	if err != nil {
		t.Fatal(err)
	}
	if updated.MustGet("defaultCompact") != "main" {
		t.Fatalf("posted latest must save as main: %s", encoded(updated))
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "{\n  \"defaultCompact\": \"main\"\n}\n" {
		t.Fatalf("stored file=%q err=%v", raw, err)
	}
	// gateway-latest is a different, still offered level.
	if updated, err := settings.Update(jsonObject(t, `{"defaultCompact":"gateway-latest"}`)); err != nil || updated.MustGet("defaultCompact") != "gateway-latest" {
		t.Fatalf("gateway-latest must stay valid: %v %v", err, updated)
	}
}

func TestValidationAndCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-settings.json")
	settings := New(path)
	for _, raw := range []string{
		`{"defaultCompact":"nope"}`, `{"defaultCompact":7}`, `{"defaultCompact":true}`, `{"defaultCompact":""}`,
		`{"newChatWorktree":"yes"}`, `{"newChatWorktree":[1]}`, `{"newChatWorktree":true}`,
		`{"newChatWorktree":{"enabled":"1"}}`, `{"newChatWorktree":{"enabled":1}}`,
		`{"newChatWorktree":{"base":"main"}}`, `{"newChatWorktree":{"base":""}}`, `{"newChatWorktree":{"base":1}}`,
	} {
		if _, err := settings.Update(jsonObject(t, raw)); err == nil {
			t.Fatalf("invalid form must be rejected: %s", raw)
		}
	}
	if _, err := settings.Update(nil); err == nil {
		t.Fatal("nil input must be rejected")
	}
	if public := settings.Public(); savedFlag(t, public, "defaultCompact") || savedFlag(t, public, "newChatWorktree") {
		t.Fatalf("rejected updates changed state: %s", encoded(public))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("rejected updates must not create the file")
	}

	// A rejected write leaves stored values alone.
	if _, err := settings.Update(jsonObject(t, `{"defaultCompact":"full","newChatWorktree":{"enabled":true,"base":"fresh"}}`)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"newChatWorktree":{"base":"nope"}}`, `{"defaultCompact":"nope"}`} {
		if _, err := settings.Update(jsonObject(t, raw)); err == nil {
			t.Fatalf("invalid form must be rejected: %s", raw)
		}
	}
	if kept := New(path).Public(); kept.MustGet("defaultCompact") != "full" || encoded(kept.MustGet("newChatWorktree")) != encoded(worktree(true, "fresh")) {
		t.Fatalf("rejected update corrupted the stored values: %s", encoded(kept))
	}

	// Corrupt or unknown files fall back item by item instead of blocking
	// reads. want is [compaction saved, worktree saved].
	for raw, want := range map[string][2]bool{
		"not json": {false, false},
		`[1]`:      {false, false},
		`{"defaultCompact":"legacy-level","newChatWorktree":{"enabled":"yes"}}`: {false, false},
		`{"defaultCompact":"full","newChatWorktree":{"base":"nope"}}`:           {true, false},
		`{"newChatWorktree":{"enabled":true}}`:                                  {false, true},
	} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		public := New(path).Public()
		if savedFlag(t, public, "defaultCompact") != want[0] || savedFlag(t, public, "newChatWorktree") != want[1] {
			t.Fatalf("file %q saved flags=%s, want %v", raw, encoded(public.MustGet("saved")), want)
		}
		if !want[0] && public.MustGet("defaultCompact") != DefaultCompact {
			t.Fatalf("file %q did not fall back to the default level: %s", raw, encoded(public))
		}
		wantWorktree := worktree(want[1], DefaultWorktreeBase)
		if encoded(public.MustGet("newChatWorktree")) != encoded(wantWorktree) {
			t.Fatalf("file %q worktree default=%s, want %s", raw, encoded(public.MustGet("newChatWorktree")), encoded(wantWorktree))
		}
	}
}

func jsonObject(t *testing.T, raw string) *jsoncompat.Object {
	t.Helper()
	value, err := jsoncompat.Unmarshal([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return value.(*jsoncompat.Object)
}
