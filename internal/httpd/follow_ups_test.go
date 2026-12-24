package httpd

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type followUpFixture struct {
	t           *testing.T
	server      *Server
	token, csrf string
	path        string
}

func newFollowUpFixture(t *testing.T) *followUpFixture {
	t.Helper()
	dir := t.TempDir()
	server, token, csrf := newFeatureServer(t, dir)
	f := &followUpFixture{t: t, server: server, token: token, csrf: csrf, path: filepath.Join(dir, "follow-ups.json")}
	f.reload()
	return f
}

func (f *followUpFixture) reload() {
	f.t.Helper()
	store, err := LoadFollowUps(f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.server.FollowUps = store
}

func (f *followUpFixture) request(method, target, body string, want int) *jsoncompat.Object {
	f.t.Helper()
	response := featureRequest(f.server, f.token, f.csrf, method, target, body)
	if response.Code != want {
		f.t.Fatalf("%s %s: HTTP %d %s, want %d", method, target, response.Code, response.Body.String(), want)
	}
	return decodeBody(f.t, response)
}

func (f *followUpFixture) mark(id string, marked bool) *jsoncompat.Object {
	f.t.Helper()
	return f.request(http.MethodPost, "/api/sessions/"+id+"/follow-up?host=local", fmt.Sprintf(`{"marked":%v}`, marked), http.StatusOK)
}

func followUpKeysOf(result *jsoncompat.Object, field string) map[string]bool {
	keys := map[string]bool{}
	list, _ := result.MustGet(field).(*jsoncompat.Array)
	if list == nil {
		return keys
	}
	for _, item := range list.Items {
		row := item.(*jsoncompat.Object)
		keys[activityKey(stringField(row, "host"), stringField(row, "id"))] = true
	}
	return keys
}

// Reading the chat, a new terminal turn and a restart must all leave the mark
// alone; only the explicit request removes it.
func TestFollowUpOnlyClearsManually(t *testing.T) {
	f := newFollowUpFixture(t)
	activity, err := LoadActivity(filepath.Join(filepath.Dir(f.path), "session-activity.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.server.Activity = activity
	f.mark("thread-1", true)
	first := f.server.FollowUps.snapshot()["local|thread-1"]
	if err := f.server.observeActivity(activityRows(activityRow("thread-1", "turn-1", "completed")), "local|thread-1"); err != nil {
		t.Fatal(err)
	}
	f.request(http.MethodPost, "/api/sessions/thread-1/read?host=local", `{}`, http.StatusOK)
	f.reload()
	if !followUpKeysOf(f.request(http.MethodGet, "/api/sessions", "", http.StatusOK), "followUps")["local|thread-1"] {
		t.Fatal("the mark was lost without a manual clear")
	}
	f.mark("thread-1", true)
	if again := f.server.FollowUps.snapshot()["local|thread-1"]; first == 0 || again != first {
		t.Fatalf("marking again changed the time: %d → %d", first, again)
	}
	if left := followUpKeysOf(f.mark("thread-1", false), "followUps"); len(left) != 0 {
		t.Fatalf("after clearing: %v", left)
	}
	f.reload()
	if len(f.server.FollowUps.snapshot()) != 0 {
		t.Fatal("the clear was not saved")
	}
}

func TestFollowUpRejectsBadRequestsAndFailedSaves(t *testing.T) {
	f := newFollowUpFixture(t)
	f.request(http.MethodPost, "/api/sessions/thread-1/follow-up?host=local", `{"marked":"yes"}`, http.StatusBadRequest)
	f.server.Creations = &creations{entries: map[string]*creationEntry{"req": {ID: "worker-1", Project: "team-execution:team-1"}}}
	f.request(http.MethodPost, "/api/sessions/worker-1/follow-up?host=local", `{"marked":true}`, http.StatusConflict)

	f.server.FollowUps.path = filepath.Join(filepath.Dir(f.path), "missing", "follow-ups.json")
	f.request(http.MethodPost, "/api/sessions/thread-1/follow-up?host=local", `{"marked":true}`, http.StatusInternalServerError)
	if len(f.server.FollowUps.snapshot()) != 0 {
		t.Fatal("a mark that was not saved is shown")
	}

	if err := os.WriteFile(f.path, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFollowUps(f.path); err == nil {
		t.Fatal("a damaged ledger must not be treated as empty")
	}
	f.server.FollowUps = nil
	f.request(http.MethodPost, "/api/sessions/thread-1/follow-up?host=local", `{"marked":true}`, http.StatusConflict)
	if _, ok := f.request(http.MethodGet, "/api/sessions", "", http.StatusOK).Get("followUps"); ok {
		t.Fatal("a gateway without the ledger must not advertise it")
	}
}

// A marked chat older than the first page still comes with it, once.
func TestFollowUpSessionsIgnorePaging(t *testing.T) {
	f := newFollowUpFixture(t)
	source, db := discoveryFixture(t)
	f.server.Store = source.Store
	for i := range 130 {
		if _, err := db.Exec(`INSERT INTO threads (id,name,title,cwd,updated_at,archived,originator,source,rollout_path)
			VALUES (?,?,?,'/work',?,?,'Codex Desktop','desktop','')`, fmt.Sprintf("bulk-%03d", i), "会话", "会话", 1000-i, i == 129); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"bulk-000", "bulk-120", "bulk-129", "gone-0001"} {
		f.mark(id, true)
	}
	list := f.request(http.MethodGet, "/api/sessions", "", http.StatusOK)
	page := followUpKeysOf(list, "sessions")
	if len(page) != 100 || !page["local|bulk-000"] || page["local|bulk-120"] {
		t.Fatalf("first page: %d rows", len(page))
	}
	// Archived and vanished chats have no row in this view.
	beyond := followUpKeysOf(list, "followUpSessions")
	if len(beyond) != 1 || !beyond["local|bulk-120"] {
		t.Fatalf("marked chats beyond the page: %v", beyond)
	}
	for _, target := range []string{"/api/sessions?offset=100", "/api/sessions?q=" + "%E4%BC%9A%E8%AF%9D"} {
		if extra := followUpKeysOf(f.request(http.MethodGet, target, "", http.StatusOK), "followUpSessions"); len(extra) != 0 {
			t.Fatalf("%s carries %v", target, extra)
		}
	}
	if archived := followUpKeysOf(f.request(http.MethodGet, "/api/sessions?archived=true", "", http.StatusOK), "sessions"); !archived["local|bulk-129"] {
		t.Fatalf("archived view: %v", archived)
	}
}

func TestFollowUpMatchesEveryIDOfALazySession(t *testing.T) {
	f := newFollowUpFixture(t)
	manager := acpruntime.NewCommand([]string{"/usr/bin/false"})
	manager.Kind = "zcode"
	manager.Created = acpruntime.LoadCreated(filepath.Join(t.TempDir(), "created-sessions.json"))
	manager.Created.Remember("zcode", "placeholder-1", "/tmp", "新聊天", 1)
	manager.Created.Remember("zcode", "placeholder-2", "/tmp", "别的聊天", 2)
	materialized := false
	manager.Canonical = func(id string) string {
		if materialized && id == "placeholder-1" {
			return "sess_backend-1"
		}
		return ""
	}
	f.server.ACPAgents = map[string]*acpruntime.Manager{"zcode": manager}
	f.mark("placeholder-1", true)
	materialized = true
	both := map[string]int64{"local|placeholder-1": 0, "local|sess_backend-1": 0}
	check := func(step string) {
		t.Helper()
		marks := f.server.followUpMarks()
		for key := range both {
			if marks[key] == 0 || len(marks) != len(both) {
				t.Fatalf("%s: %v", step, marks)
			}
		}
	}
	check("marked before the backend id existed")
	f.mark("sess_backend-1", true)
	if len(f.server.FollowUps.snapshot()) != 1 {
		t.Fatal("the same chat was marked twice")
	}
	f.mark("sess_backend-1", false)
	if left := f.server.followUpMarks(); len(left) != 0 {
		t.Fatalf("cleared by backend id: %v", left)
	}
	f.mark("sess_backend-1", true)
	check("marked by backend id")
	f.mark("placeholder-1", false)
	if left := f.server.followUpMarks(); len(left) != 0 {
		t.Fatalf("cleared by placeholder: %v", left)
	}
}

func TestFollowUpGoesAwayWithADeletedChat(t *testing.T) {
	f := newFollowUpFixture(t)
	manager := acpruntime.NewCommand([]string{"/usr/bin/false"})
	manager.Kind = "kimi"
	manager.Created = acpruntime.LoadCreated(filepath.Join(t.TempDir(), "created-sessions.json"))
	manager.Created.Remember("kimi", "session-1", "/tmp", "聊天", 1)
	f.server.ACPAgents = map[string]*acpruntime.Manager{"kimi": manager}
	f.mark("session-1", true)
	f.mark("session-2", true)
	f.request(http.MethodPost, "/api/sessions/session-1/delete?host=local", `{}`, http.StatusOK)
	if left := f.server.FollowUps.snapshot(); len(left) != 1 || left["local|session-2"] == 0 {
		t.Fatalf("after deleting: %v", left)
	}
	// Chats removed through team management are only hidden.
	f.server.hideSessions("session-2")
	if left := f.server.followUpMarks(); len(left) != 0 {
		t.Fatalf("a hidden chat is still marked: %v", left)
	}
}

func TestFollowUpBumpsListRevision(t *testing.T) {
	f := newFollowUpFixture(t)
	f.server.StartDiscovery()
	defer f.server.StopDiscovery()
	before := f.server.discovery.Revision()
	result := f.mark("thread-1", true)
	if got := fmt.Sprint(result.MustGet("listRevision")); got != fmt.Sprint(before+1) {
		t.Fatalf("listRevision = %s, want %d", got, before+1)
	}
}

func TestFollowUpMarksRemoteChatsPerHost(t *testing.T) {
	server, token, csrf, _ := newRemoteServer(t)
	store, err := LoadFollowUps(filepath.Join(t.TempDir(), "follow-ups.json"))
	if err != nil {
		t.Fatal(err)
	}
	server.FollowUps = store
	f := &followUpFixture{t: t, server: server, token: token, csrf: csrf}
	hosts := readAppHosts(server.CodexHome)
	host := ""
	for id, item := range hosts.hosts {
		if item.Alias == "devbox" {
			host = id
		}
	}
	f.request(http.MethodPost, "/api/sessions/remote-1/follow-up?host="+host, `{"marked":true}`, http.StatusOK)
	list := f.request(http.MethodGet, "/api/sessions", "", http.StatusOK)
	if marks := followUpKeysOf(list, "followUps"); len(marks) != 1 || !marks[host+"|remote-1"] || !followUpKeysOf(list, "sessions")[host+"|remote-1"] {
		t.Fatalf("remote mark: %v", marks)
	}
}
