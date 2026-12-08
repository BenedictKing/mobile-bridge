package httpd

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/jev"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/notifications"
)

func TestActivityAndJevRoutesUseAuthenticatedGoState(t *testing.T) {
	authenticator := auth.NewAuth(auth.Config{Mode: "none"})
	token, session, err := authenticator.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	server := New(authenticator, fsys{}, 8790, "instance")
	server.Jev = jev.New(t.TempDir() + "/jev.json")

	activity := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8790/api/activity", strings.NewReader(`{"hosts":{"local":["thread-1"]}}`))
	activity.Host = "127.0.0.1:8790"
	activity.Header.Set("Origin", "http://127.0.0.1:8790")
	activity.Header.Set("X-CSRF-Token", session.MustGet("csrf").(string))
	activity.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, activity)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"sessions"`) {
		t.Fatalf("activity status=%d body=%s", response.Code, response.Body.String())
	}

	read := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8790/api/jev", nil)
	read.Host = "127.0.0.1:8790"
	read.Header.Set("Origin", "http://127.0.0.1:8790")
	read.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	response = httptest.NewRecorder()
	server.ServeHTTP(response, read)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"configured": false`) {
		t.Fatalf("jev read status=%d body=%s", response.Code, response.Body.String())
	}

	update := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8790/api/jev", strings.NewReader(`{"baseUrl":"","model":"","autoApprove":false,"autoContinue":true}`))
	update.Host = "127.0.0.1:8790"
	update.Header.Set("Origin", "http://127.0.0.1:8790")
	update.Header.Set("X-CSRF-Token", session.MustGet("csrf").(string))
	update.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	response = httptest.NewRecorder()
	server.ServeHTTP(response, update)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"autoContinue": true`) {
		t.Fatalf("jev update status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestACPActivityIncludesTurnAndPendingRequests(t *testing.T) {
	dir := t.TempDir()
	manager := acpruntime.NewCommand(featureAgent(t, dir))
	defer manager.Close()
	authenticator := auth.NewAuth(auth.Config{Mode: "none"})
	token, session, err := authenticator.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	csrf, _ := session.MustGet("csrf").(string)
	server := New(authenticator, fsys{}, 8790, "instance")
	server.ACPAgents = map[string]*acpruntime.Manager{"kimi": manager}
	server.NotificationDir = t.TempDir()
	override := jsoncompat.NewObject()
	override.Set("requests", "off")
	override.Set("completion", "on")
	if _, err := notifications.NewPolicyManager(server.NotificationDir).Chat("local", "km-feature", override); err != nil {
		t.Fatal(err)
	}
	request := func(target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8790"+target, strings.NewReader(body))
		req.Host = "127.0.0.1:8790"
		req.Header.Set("Origin", "http://127.0.0.1:8790")
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	created := request("/api/sessions", `{"agent":"kimi","cwd":`+jsonText(dir)+`,"title":"活动状态","id":"7aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}`)
	if created.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	if sent := request("/api/sessions/km-feature/send", `{"text":"完成一轮"}`); sent.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", sent.Code, sent.Body.String())
	}
	time.Sleep(120 * time.Millisecond)
	live := manager.Get("km-feature")
	if live == nil {
		t.Fatal("missing live ACP session")
	}
	live.View.Requests = append(live.View.Requests, jsoncompat.NewObject())
	response := request("/api/activity", `{"hosts":{"local":["km-feature"]}}`)
	body := response.Body.String()
	for _, needle := range []string{`"turnId":`, `"turnStatus": "completed"`, `"pendingRequests": 1`, `"pending": true`, `"recency": ` + strconv.FormatInt(live.LastActivity(), 10),
		`"notify": {`, `"requests": false`, `"completion": true`} {
		if !strings.Contains(body, needle) {
			t.Fatalf("activity missing %s: %s", needle, body)
		}
	}
	if read := request("/api/sessions/km-feature/read", `{}`); read.Code != http.StatusOK {
		t.Fatalf("read status=%d body=%s", read.Code, read.Body.String())
	}
	afterRead := request("/api/activity", `{"hosts":{"local":["km-feature"]}}`)
	if !strings.Contains(afterRead.Body.String(), `"pending": false`) {
		t.Fatalf("read state missing from activity: %s", afterRead.Body.String())
	}
}

func TestACPActivityPreservesReadStateAcrossRestartAndNativeReplay(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(dir, "session-activity.json")
	authenticator := auth.NewAuth(auth.Config{Mode: "none"})
	token, session, err := authenticator.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	csrf := session.MustGet("csrf").(string)
	newGateway := func() *Server {
		t.Helper()
		server := New(authenticator, fsys{}, 8791, "instance")
		server.Activity, err = LoadActivity(ledger)
		if err != nil {
			t.Fatal(err)
		}
		return server
	}
	post := func(server *Server, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		response := featureRequest(server, token, csrf, http.MethodPost, path, body)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
		return response
	}
	before := newGateway()
	if err := before.observeActivity(activityRows(
		activityRow("viewed", "previous-live-73", "completed"),
		activityRow("unviewed", "previous-live-19", "failed"),
	), ""); err != nil {
		t.Fatal(err)
	}
	post(before, "/api/sessions/viewed/read", `{}`)
	server := newGateway()
	manager := acpruntime.NewCommand(nil)
	manager.Kind = "claude"
	manager.NativeInterval = 5 * time.Millisecond
	defer manager.Close()
	var desktopFinished atomic.Bool
	manager.NativeTranscript = func(id string) (*acpview.NativeSnapshot, error) {
		builder := acpview.NewNativeBuilder(id)
		builder.User("原生转录的问题")
		if id != "in-flight" || desktopFinished.Load() {
			builder.Agent("原生转录的回答")
		}
		return builder.Snapshot(false), nil
	}
	server.ACPAgents = map[string]*acpruntime.Manager{"claude": manager}
	for _, id := range []string{"viewed", "unviewed", "old-history", "in-flight"} {
		if _, err := manager.OpenHistory(id, dir); err != nil {
			t.Fatal(err)
		}
	}
	poll := func(server *Server) map[string]*jsoncompat.Object {
		t.Helper()
		response := post(server, "/api/activity", `{"hosts":{"local":["viewed","unviewed","old-history","in-flight"]}}`)
		value, err := jsoncompat.Unmarshal(response.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		rows := map[string]*jsoncompat.Object{}
		for _, item := range value.(*jsoncompat.Object).MustGet("sessions").(*jsoncompat.Array).Items {
			row := item.(*jsoncompat.Object)
			rows[row.MustGet("id").(string)] = row
		}
		return rows
	}
	rows := poll(server)
	if rows["viewed"].MustGet("pending") != false || rows["unviewed"].MustGet("pending") != true ||
		rows["unviewed"].MustGet("turnStatus") != "failed" || rows["old-history"].MustGet("pending") != nil ||
		rows["in-flight"].MustGet("status") != "active" {
		t.Fatalf("replay replaced persisted activity: %+v", rows)
	}
	// A visible chat can be outside the current page and still be marked read.
	post(server, "/api/activity", `{"hosts":{},"visible":"local|unviewed"}`)
	server.Activity, err = LoadActivity(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if row := poll(server)["unviewed"]; row.MustGet("pending") != false {
		t.Fatalf("viewing a chat outside the list was not persisted: %s", jsoncompat.EncodeCompact(row))
	}
	desktopFinished.Store(true)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if row := poll(server)["in-flight"]; row.MustGet("pending") == true && row.MustGet("turnStatus") == "completed" {
			return
		}
	}
	t.Fatal("a native turn that finished after history loaded did not become unread")
}

// TestACPActivityPollDoesNotKeepIdleSessionsAlive：状态点轮询覆盖侧栏每一行，
// 不能刷新空闲会话的空闲计时，否则只要有客户端开着，清扫器就永远回收不了。
func TestACPActivityPollDoesNotKeepIdleSessionsAlive(t *testing.T) {
	dir := t.TempDir()
	manager := acpruntime.NewCommand(featureAgent(t, dir))
	defer manager.Close()
	authenticator := auth.NewAuth(auth.Config{Mode: "none"})
	token, session, err := authenticator.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	csrf, _ := session.MustGet("csrf").(string)
	server := New(authenticator, fsys{}, 8790, "instance")
	server.ACPAgents = map[string]*acpruntime.Manager{"kimi": manager}
	server.NotificationDir = t.TempDir()
	request := func(target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8790"+target, strings.NewReader(body))
		req.Host = "127.0.0.1:8790"
		req.Header.Set("Origin", "http://127.0.0.1:8790")
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	if created := request("/api/sessions", `{"agent":"kimi","cwd":`+jsonText(dir)+`,"title":"空闲回收","id":"7aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}`); created.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	live := manager.Peek("km-feature")
	if live == nil {
		t.Fatal("missing live ACP session")
	}
	time.Sleep(150 * time.Millisecond)
	if response := request("/api/activity", `{"hosts":{"local":["km-feature"]}}`); !strings.Contains(response.Body.String(), `"connected": true`) {
		t.Fatalf("activity should report the live handle: %s", response.Body.String())
	}
	if idle := live.IdleFor(); idle < 150*time.Millisecond {
		t.Fatalf("activity poll restamped the idle clock: idle=%v", idle)
	}
	if closed := manager.SweepIdle(100 * time.Millisecond); closed != 1 {
		t.Fatalf("idle session should be swept after an activity poll: closed=%d", closed)
	}
}
