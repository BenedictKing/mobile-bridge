package usersettings

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestDefaultCompactUnsavedUntilFirstSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-settings.json")
	settings := New(path)
	public := settings.Public()
	if public.MustGet("defaultCompact") != DefaultCompact || public.MustGet("configured") != false {
		t.Fatalf("fresh settings wrong: %s", public)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("reading a fresh gateway must not create the file")
	}

	// An empty form is a no-op: it neither creates the file nor marks the
	// default as saved, which would stop clients from adopting a legacy value.
	if _, err := settings.Update(jsonObject(t, `{"unknown":"ignored"}`)); err != nil {
		t.Fatal(err)
	}
	if settings.Public().MustGet("configured") != false {
		t.Fatal("empty update must not mark the default as configured")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("empty update must not create the file")
	}

	updated, err := settings.Update(jsonObject(t, `{"defaultCompact":"gateway-full","unknown":"ignored"}`))
	if err != nil {
		t.Fatal(err)
	}
	if updated.MustGet("defaultCompact") != "gateway-full" || updated.MustGet("configured") != true {
		t.Fatalf("update result wrong: %s", updated)
	}

	// A fresh instance reads the persisted file: the write really landed.
	reloaded := New(path)
	if reloaded.Public().MustGet("defaultCompact") != "gateway-full" || reloaded.Public().MustGet("configured") != true {
		t.Fatalf("persistence lost across instances: %s", reloaded.Public())
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stored file mode=%v err=%v", info.Mode(), err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("tmp file left behind after rename")
	}

	// Saving the default level explicitly still counts as configured.
	if _, err := settings.Update(jsonObject(t, `{"defaultCompact":"main"}`)); err != nil {
		t.Fatal(err)
	}
	if saved := New(path).Public(); saved.MustGet("defaultCompact") != "main" || saved.MustGet("configured") != true {
		t.Fatalf("explicit default not persisted: %s", saved)
	}
}

func TestDefaultCompactValidationAndCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-settings.json")
	settings := New(path)
	for _, raw := range []string{
		`{"defaultCompact":"nope"}`, `{"defaultCompact":7}`, `{"defaultCompact":true}`, `{"defaultCompact":""}`,
	} {
		if _, err := settings.Update(jsonObject(t, raw)); err == nil {
			t.Fatalf("invalid defaultCompact must be rejected: %s", raw)
		}
	}
	if _, err := settings.Update(nil); err == nil {
		t.Fatal("nil input must be rejected")
	}
	if _, err := settings.Update(jsonObject(t, `{"defaultCompact":"latest"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Update(jsonObject(t, `{"defaultCompact":"nope"}`)); err == nil {
		t.Fatal("invalid level must be rejected")
	}
	if kept := New(path).Public(); kept.MustGet("defaultCompact") != "latest" || kept.MustGet("configured") != true {
		t.Fatalf("rejected update corrupted the stored value: %s", kept)
	}

	// Corrupt, non-object and unknown-value files all fall back to the unsaved
	// default instead of blocking reads.
	for _, content := range []string{"not json", `[1]`, `{"defaultCompact":"legacy-level"}`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if fallback := New(path).Public(); fallback.MustGet("defaultCompact") != DefaultCompact || fallback.MustGet("configured") != false {
			t.Fatalf("corrupt file %q did not fall back: %s", content, fallback)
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
