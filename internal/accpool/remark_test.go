package accpool

import (
	"context"
	"strings"
	"testing"
)

func TestSetRemark(t *testing.T) {
	m := newTestManager(t)
	acc, _, err := m.upsert("kimi", &Account{UserID: "u1", RefreshToken: "rt1", Label: "登月者8108"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if acc.DisplayName() != "登月者8108" {
		t.Fatalf("display name without remark: %q", acc.DisplayName())
	}

	if err := m.SetRemark("kimi", acc.ID, "  小米 14 注册  "); err != nil {
		t.Fatalf("set remark: %v", err)
	}
	stored, err := m.loadAccount("kimi", acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Remark != "小米 14 注册" || stored.DisplayName() != "小米 14 注册" {
		t.Fatalf("stored remark: %+v", stored)
	}
	// The remark only renames what the user sees; the provider label stays.
	if stored.Label != "登月者8108" {
		t.Fatalf("label was overwritten: %q", stored.Label)
	}
	row := m.view(stored, "")
	if row.MustGet("remark") != "小米 14 注册" || row.MustGet("label") != "登月者8108" {
		t.Fatalf("view: %v %v", row.MustGet("remark"), row.MustGet("label"))
	}

	// A later capture or re-login of the same account replaces its tokens and
	// label, but must not drop the user's remark.
	if _, _, err := m.upsert("kimi", &Account{UserID: "u1", RefreshToken: "rt2", Label: "新昵称"}); err != nil {
		t.Fatalf("re-capture: %v", err)
	}
	stored, err = m.loadAccount("kimi", acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Label != "新昵称" || stored.Remark != "小米 14 注册" {
		t.Fatalf("re-capture lost the remark: label=%q remark=%q", stored.Label, stored.Remark)
	}

	// An empty name clears the remark and restores the label as display name.
	if err := m.SetRemark("kimi", acc.ID, "   "); err != nil {
		t.Fatalf("clear remark: %v", err)
	}
	if stored, err = m.loadAccount("kimi", acc.ID); err != nil {
		t.Fatal(err)
	}
	if stored.Remark != "" || stored.DisplayName() != "新昵称" {
		t.Fatalf("cleared remark: %+v", stored)
	}

	// Validation leaves the stored remark untouched.
	if err := m.SetRemark("kimi", acc.ID, strings.Repeat("字", maxRemarkRunes)); err != nil {
		t.Fatalf("max-length remark: %v", err)
	}
	if err := m.SetRemark("kimi", acc.ID, strings.Repeat("字", maxRemarkRunes+1)); err == nil {
		t.Fatal("over-long remark must be rejected")
	}
	if err := m.SetRemark("kimi", acc.ID, "小米\n14"); err == nil {
		t.Fatal("control characters must be rejected")
	}
	if stored, err = m.loadAccount("kimi", acc.ID); err != nil {
		t.Fatal(err)
	}
	if want := strings.Repeat("字", maxRemarkRunes); stored.Remark != want {
		t.Fatalf("rejected updates changed the remark: %q", stored.Remark)
	}

	for name, call := range map[string]func() error{
		"missing account": func() error { return m.SetRemark("kimi", "u_missing", "x") },
		"unsafe id":       func() error { return m.SetRemark("kimi", "../escape", "x") },
		"unsupported kind": func() error {
			return m.SetRemark("codex", acc.ID, "x")
		},
	} {
		if err := call(); err == nil {
			t.Fatalf("%s must be rejected", name)
		}
	}
}

// Switch refusals and quota-exhaustion notices name an account the way the
// user renamed it, and keep the old wording when no remark exists.
func TestRemarkNamesAccountsInSwitchMessages(t *testing.T) {
	m := newTestManager(t)
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	for _, acc := range []*Account{
		{ID: "u_a", Label: "账号A", UserID: "a", AccessToken: "at-a", RefreshToken: "rt-a",
			ExpiresAt: m.now().Unix() + 86400, ExpiresIn: 86400, Status: StatusActive},
		{ID: "u_b", Label: "账号B", UserID: "b", AccessToken: "at-b", RefreshToken: "rt-b",
			ExpiresAt: m.now().Unix() + 86400, ExpiresIn: 86400, Status: StatusReauthRequired},
	} {
		if err := m.saveAccount("kimi", acc); err != nil {
			t.Fatal(err)
		}
	}
	err := m.Switch(context.Background(), "kimi", "u_b", "manual", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "账号 账号B 不可用") {
		t.Fatalf("refusal without remark: %v", err)
	}
	if err := m.SetRemark("kimi", "u_b", "小米 14 的号"); err != nil {
		t.Fatal(err)
	}
	err = m.Switch(context.Background(), "kimi", "u_b", "manual", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "账号 小米 14 的号 不可用") {
		t.Fatalf("refusal with remark: %v", err)
	}
}

// A remark is applied to the file as it is on disk when the write gets the
// pool lock: a quota refresh that saved just before keeps its quota.
func TestSetRemarkKeepsConcurrentRefresh(t *testing.T) {
	m := newTestManager(t)
	acc := &Account{ID: "u_lock", Label: "账号", RefreshToken: "rt", Status: StatusActive}
	if err := m.saveAccount("kimi", acc); err != nil {
		t.Fatal(err)
	}
	// The refresh path: load, attach a quota, save (under the pool lock).
	m.mu.Lock()
	fresh, err := m.loadAccount("kimi", acc.ID)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	fresh.Quota = &Quota{}
	fresh.QuotaUpdatedAt = 42
	if err := m.saveAccount("kimi", fresh); err != nil {
		t.Fatal(err)
	}
	if err := m.SetRemark("kimi", acc.ID, "备注"); err != nil {
		t.Fatal(err)
	}
	stored, err := m.loadAccount("kimi", acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Remark != "备注" || stored.QuotaUpdatedAt != 42 || stored.Quota == nil {
		t.Fatalf("remark write clobbered the refresh: %+v", stored)
	}
}
