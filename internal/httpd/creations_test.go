package httpd

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acp"
	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
)

func mustLoadCreations(t *testing.T, path string) *creations {
	t.Helper()
	ledger, err := LoadCreations(path)
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

func TestCreationsRejectsCorruptHistoryAndFailedClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creations.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ledger, err := LoadCreations(path); err == nil || ledger != nil {
		t.Fatalf("corrupt history must fail startup: ledger=%v err=%v", ledger, err)
	}
	ledger := mustLoadCreations(t, filepath.Join(t.TempDir(), "missing", "creations.json"))
	if _, claimed, err := ledger.begin("request-1", &creationEntry{Agent: "kimi"}); err == nil || claimed {
		t.Fatalf("failed durable claim: claimed=%v err=%v", claimed, err)
	}
	if ledger.lookup("request-1") != nil {
		t.Fatal("failed claim must roll back in memory")
	}
}

func TestCreationsFailedCompletionRetainsClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creations.json")
	ledger := mustLoadCreations(t, path)
	if _, claimed, err := ledger.begin("request-1", &creationEntry{Agent: "kimi"}); err != nil || !claimed {
		t.Fatalf("claim: claimed=%v err=%v", claimed, err)
	}
	ledger.path = filepath.Join(t.TempDir(), "missing", "creations.json")
	if err := ledger.complete("request-1", "sess-created"); err == nil {
		t.Fatal("completion persistence failure must surface")
	}
	if entry := ledger.lookup("request-1"); entry == nil || entry.ID != "" {
		t.Fatalf("unknown result must retain id-less claim: %+v", entry)
	}
	reloaded := mustLoadCreations(t, path)
	if entry := reloaded.lookup("request-1"); entry == nil || entry.ID != "" {
		t.Fatalf("durable claim lost: %+v", entry)
	}
}

func TestCreationsReleaseRetriesOnlyIdlessClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creations.json")
	ledger := mustLoadCreations(t, path)
	if _, claimed, err := ledger.begin("request-1", &creationEntry{Agent: "kimi"}); err != nil || !claimed {
		t.Fatalf("claim: claimed=%v err=%v", claimed, err)
	}
	if err := ledger.release("request-1"); err != nil {
		t.Fatal(err)
	}
	if entry := mustLoadCreations(t, path).lookup("request-1"); entry != nil {
		t.Fatalf("released claim must stay deleted after reload: %+v", entry)
	}
	if _, claimed, err := ledger.begin("request-1", &creationEntry{Agent: "kimi"}); err != nil || !claimed {
		t.Fatalf("retry claim: claimed=%v err=%v", claimed, err)
	}
	if err := ledger.complete("request-1", "sess-created"); err != nil {
		t.Fatal(err)
	}
	if err := ledger.release("request-1"); err != nil {
		t.Fatal(err)
	}
	if entry := ledger.lookup("request-1"); entry == nil || entry.ID != "sess-created" {
		t.Fatalf("completed creation must not be released: %+v", entry)
	}
}

func TestCreationsDispatchClaimSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creations.json")
	ledger := mustLoadCreations(t, path)
	if _, claimed, err := ledger.begin("request-1", &creationEntry{Agent: "kimi", ID: "sess-1"}); err != nil || !claimed {
		t.Fatalf("claim: claimed=%v err=%v", claimed, err)
	}
	if claimed, err := ledger.beginDispatch("request-1"); err != nil || !claimed {
		t.Fatalf("dispatch: claimed=%v err=%v", claimed, err)
	}
	reloaded := mustLoadCreations(t, path)
	if claimed, err := reloaded.beginDispatch("request-1"); err != nil || claimed {
		t.Fatalf("dispatch replay: claimed=%v err=%v", claimed, err)
	}
	reloaded.path = filepath.Join(t.TempDir(), "missing", "creations.json")
	if err := reloaded.markSent("request-1"); err == nil {
		t.Fatal("sent state must report persistence failure")
	}
	if entry := reloaded.lookup("request-1"); entry == nil || entry.State != "dispatching" || entry.Sent {
		t.Fatalf("failed completion reopened dispatch: %+v", entry)
	}
	if err := reloaded.markWaiting("request-1", "late timeout"); err == nil {
		t.Fatal("later state update must report persistence failure")
	}
	if entry := reloaded.lookup("request-1"); entry == nil || entry.State != "dispatching" {
		t.Fatalf("late update overwrote dispatch claim: %+v", entry)
	}
	reloaded.path = path
	if err := reloaded.markWaiting("request-1", "late timeout"); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.markPrepared("request-1"); err != nil {
		t.Fatal(err)
	}
	if entry := reloaded.lookup("request-1"); entry == nil || entry.State != "dispatching" {
		t.Fatalf("late state update reopened dispatch: %+v", entry)
	}
	if reconciled, err := reloaded.reconcileMigrationDispatch("request-1"); err != nil || !reconciled {
		t.Fatalf("known acceptance should be persisted without sending again: reconciled=%v err=%v", reconciled, err)
	}
	if entry := mustLoadCreations(t, path).lookup("request-1"); !entry.Sent || entry.State != "sent" {
		t.Fatalf("reconciled acceptance did not survive restart: %+v", entry)
	}
}

func TestCloseUncertainMigrationAllowsHandoffWithoutMarkingSent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creations.json")
	ledger := mustLoadCreations(t, path)
	if _, claimed, err := ledger.begin("request-1", &creationEntry{
		Agent: "codex", Project: "project", Title: "移入聊天", Host: "local",
		ID: "target-1", State: "created", Message: "saved transcript",
	}); err != nil || !claimed {
		t.Fatalf("begin: claimed=%v err=%v", claimed, err)
	}
	if claimed, err := ledger.beginDispatch("request-1"); err != nil || !claimed {
		t.Fatalf("dispatch: claimed=%v err=%v", claimed, err)
	}
	if _, err := ledger.closeUncertainMigration("request-1", "target-1", false); err == nil {
		t.Fatal("closing uncertain migration requires target verification")
	}
	if _, err := ledger.closeUncertainMigration("request-1", "target-1", true); err == nil {
		t.Fatal("cannot close tracking while the send is in flight")
	}
	ledger.finishDispatch("request-1")
	if _, err := ledger.closeUncertainMigration("request-1", "other-target", true); err == nil {
		t.Fatal("cannot close tracking from a different session")
	}
	if state, err := ledger.closeUncertainMigration("request-1", "target-1", true); state != "tracking_closed" || err != nil {
		t.Fatalf("close tracking: state=%q err=%v", state, err)
	}
	if _, entry := ledger.migrationTarget("target-1", false); entry != nil {
		t.Fatalf("closed tracking still blocks handoff: %+v", entry)
	}
	requestID, closed := ledger.migrationTarget("target-1", true)
	if requestID != "request-1" || closed == nil || closed.State != "tracking_closed" || closed.Sent {
		t.Fatalf("closing tracking must not claim delivery: id=%q entry=%+v", requestID, closed)
	}
	if _, pending := ledger.pendingForTarget("target-1"); pending != nil {
		t.Fatalf("tracking-closed migration remains pending for retry: %+v", pending)
	}
	if claimed, err := ledger.beginDispatch("request-1"); err != nil || claimed {
		t.Fatalf("closed migration was claimed for replay: claimed=%v err=%v", claimed, err)
	}
	if err := ledger.markWaiting("request-1", "late timeout"); err != nil {
		t.Fatal(err)
	}
	reloaded := mustLoadCreations(t, path)
	if _, entry := reloaded.migrationTarget("target-1", true); entry == nil || entry.State != "tracking_closed" || entry.Sent {
		t.Fatalf("closed tracking state was not persisted: %+v", entry)
	}
}

// TestTeamWorkAliasesMatchesAliases：创建记录登记的是 session/new 返回的占位
// id，侧栏列表行可能用物化后的后端 id（zcode），过滤必须按别名命中。
func TestTeamWorkAliasesMatchesAliases(t *testing.T) {
	manager := acpruntime.NewCommand([]string{"/usr/bin/false"})
	manager.Kind = "zcode"
	manager.Created = acpruntime.LoadCreated(filepath.Join(t.TempDir(), "created-sessions.json"))
	manager.Created.Remember("zcode", "placeholder-1", "/tmp", "工作线", 1)
	manager.Created.Remember("zcode", "placeholder-2", "/tmp", "普通会话", 2)
	manager.Canonical = func(id string) string {
		switch id {
		case "placeholder-1":
			return "sess_backend-1"
		case "placeholder-2":
			return "sess_backend-2"
		}
		return ""
	}
	teamWork := map[string]bool{"placeholder-1": true, "sess_backend-2": true}
	expanded := teamWorkAliases(teamWork, manager)
	for _, id := range []string{"placeholder-1", "sess_backend-1", "sess_backend-2", "placeholder-2"} {
		if !expanded[id] {
			t.Fatalf("%s 应按别名命中团队工作线会话", id)
		}
	}
	if expanded["sess_other"] {
		t.Fatal("无关会话不应被过滤")
	}
	// 没有团队工作线会话时不解析任何别名，原集合直接透传。
	plain := teamWorkAliases(map[string]bool{}, manager)
	if len(plain) != 0 {
		t.Fatalf("空集合不应展开: %v", plain)
	}
}

// 一次列表刷新里别名解析的次数只与「团队工作线会话数 + 已创建会话数」有关，
// 不随列表行数相乘：逐行调用 Manager.Aliases 会让 100 行 × 512 条创建记录
// 触发五万多次映射文件解析，且全部发生在 manager 锁内。
func TestTeamWorkAliasesLookupsDoNotScaleWithRows(t *testing.T) {
	manager := acpruntime.NewCommand([]string{"/usr/bin/false"})
	manager.Kind = "zcode"
	manager.Created = acpruntime.LoadCreated(filepath.Join(t.TempDir(), "created-sessions.json"))
	for index := 0; index < 512; index++ {
		manager.Created.Remember("zcode", "created-"+strconv.Itoa(index), "/tmp", "会话", int64(index))
	}
	lookups := 0
	manager.Canonical = func(id string) string {
		lookups++
		return ""
	}
	teamWork := map[string]bool{"placeholder-team": true}
	expanded := teamWorkAliases(teamWork, manager)
	perRefresh := lookups
	// 一页 100 行的列表刷新：每行一次集合查询，不再逐行解析别名。
	for index := 0; index < 100; index++ {
		if expanded["created-"+strconv.Itoa(index)] {
			t.Fatal("普通会话被误判为团队工作线会话")
		}
	}
	if lookups != perRefresh {
		t.Fatalf("按行查询又触发 %d 次别名解析", lookups-perRefresh)
	}
	if limit := len(teamWork) + 512 + 2; perRefresh > limit {
		t.Fatalf("一次刷新解析 %d 次别名，超过 %d", perRefresh, limit)
	}
}

// 握手失败或超时发生在 session/new 之前，不可能已建出会话：应释放创建占用，
// 而不是把请求永久留在「结果不确定」。其他 ACP 超时仍按不确定处理。
func TestDefiniteCreateFailureTreatsUnsentCreateAsDefinite(t *testing.T) {
	timeout := &acp.Error{Message: "Agent 请求超时：initialize", Kind: acp.KindTimeout}
	if definiteCreateFailure(timeout) {
		t.Fatal("a bare ACP timeout must stay uncertain")
	}
	notSent := &acpruntime.CreateNotSentError{Err: timeout}
	if !definiteCreateFailure(fmt.Errorf("wrapped: %w", notSent)) {
		t.Fatal("a create that never sent session/new is a definite failure")
	}
	if !strings.Contains(notSent.Error(), "会话尚未创建") {
		t.Fatalf("message = %q", notSent.Error())
	}
}
