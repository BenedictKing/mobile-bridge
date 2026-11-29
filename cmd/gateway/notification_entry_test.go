package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/httpd"
	"github.com/BenedictKing/mobile-bridge/internal/tunnel"
)

func TestNotificationFixedEntry(t *testing.T) {
	const public = "https://bridge.example"
	const lan = "http://192.0.2.10:8787"
	for _, tc := range []struct {
		name, config string
		direct       bool
		want         string
	}{
		{"stale legacy address", `{"publicUrl":"https://old.example","connections":[{"enabled":true,"accessMode":"nas","publicUrl":"https://bridge.example/"}]}`, false, public},
		{"direct public address only", `{}`, true, public},
		{"only stale addresses", `{"publicUrl":"https://old.example","origins":["https://expired.trycloudflare.com"]}`, false, lan},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			server := httpd.New(auth.NewAuth(auth.Config{}), fstest.MapFS{}, 8787, "review")
			server.AddListenHost("192.0.2.10", false)
			server.NativeCandidates = func() []string { return []string{lan} }
			if tc.direct {
				if err := server.AddDirect(public, "https://lan.bridge.example:8788"); err != nil {
					t.Fatal(err)
				}
			}
			fixed := registerGatewayOrigins(server, trustedOrigins(dir, desktopPreferences(dir)))
			base := notificationFallbackBase(fixed, server)()
			if base != tc.want {
				t.Fatalf("notification URL = %q, want %q", base, tc.want)
			}
			req := httptest.NewRequest(http.MethodGet, base+"/api/auth", nil)
			req.Header.Set("Origin", base)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("selected entry refused by gateway: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestNotificationQuickEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local cloudflared fixture uses a POSIX shell")
	}
	const quickURL = "https://current.trycloudflare.com"
	const rotatedURL = "https://rotated.trycloudflare.com"
	const configuredURL = "https://configured.trycloudflare.com"
	const lan = "http://192.0.2.10:8787"
	dir := t.TempDir()
	exe := filepath.Join(dir, "cloudflared")
	// 每条日志由测试控制放行；marker 表明上一条已进入生产日志读取循环。
	script := `#!/bin/sh
cd "$(dirname "$0")" || exit 1
for step in url ready disconnect rotate reconnect exit; do
  while [ ! -f "$step" ]; do sleep 0.02; done
  case "$step" in
    url) echo '2026-11-29T00:00:00Z INF |  https://current.trycloudflare.com  |' >&2 ;;
    rotate) echo '2026-11-29T00:00:01Z INF |  https://rotated.trycloudflare.com  |' >&2 ;;
    ready|reconnect) echo '2026-11-29T00:00:02Z INF Registered tunnel connection connIndex=0' >&2 ;;
    disconnect) echo '2026-11-29T00:00:03Z INF Retrying connection in up to 1s connIndex=0' >&2 ;;
    exit) exit 0 ;;
  esac
  echo "processed $step" >&2
done
`
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	quick := &tunnel.Quick{Executable: exe, DataDir: dir, Port: 8787}
	if err := quick.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(quick.Close)
	server := httpd.New(auth.NewAuth(auth.Config{Mode: "none", Username: "admin"}), fstest.MapFS{}, 8787, "review")
	server.AddListenHost("192.0.2.10", false)
	server.NativeCandidates = func() []string { return []string{lan} }
	if fixed := registerGatewayOrigins(server, []string{configuredURL}); fixed != "" {
		t.Fatalf("temporary domain selected as a fixed entry: %q", fixed)
	}
	server.QuickOrigin = quick.CurrentURL
	fallback := notificationFallbackBase("", server)
	for _, tc := range []struct{ step, want string }{
		{"url", lan}, {"ready", quickURL}, {"disconnect", lan}, {"rotate", lan}, {"reconnect", rotatedURL}, {"exit", lan},
	} {
		if err := os.WriteFile(filepath.Join(dir, tc.step), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		file, marker := "tunnel.log", "processed "+tc.step
		if tc.step == "exit" {
			file, marker = "cloudflare-status.json", `"stopped"`
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			raw, _ := os.ReadFile(filepath.Join(dir, file))
			if strings.Contains(string(raw), marker) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("did not observe %s: %s", tc.step, raw)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if base := fallback(); base != tc.want {
			t.Fatalf("%s: notification URL = %q, want %q", tc.step, base, tc.want)
		}
		for _, origin := range []string{quickURL, rotatedURL, configuredURL, "https://unconfigured.trycloudflare.com"} {
			req := httptest.NewRequest(http.MethodPost, origin+"/api/login", strings.NewReader(`{"username":"admin","password":""}`))
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if origin == tc.want || origin == configuredURL {
				if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Set-Cookie"), "; Secure") {
					t.Fatalf("%s: active origin login = %d, secure cookie = %v", tc.step, rec.Code, rec.Result().Cookies())
				}
			} else if rec.Code != http.StatusForbidden {
				t.Fatalf("%s: inactive origin %s returned %d", tc.step, origin, rec.Code)
			}
		}
		if tc.step == "ready" {
			fixed := registerGatewayOrigins(server, []string{"https://fixed.example"})
			if notificationFallbackBase(fixed, server)() != "https://fixed.example" {
				t.Fatal("ready Quick Tunnel took precedence over fixed entry")
			}
			unregistered := httpd.New(auth.NewAuth(auth.Config{}), fstest.MapFS{}, 8787, "other")
			unregistered.AddListenHost("192.0.2.10", false)
			unregistered.NativeCandidates = server.NativeCandidates
			if got := notificationFallbackBase("", unregistered)(); got != lan {
				t.Fatalf("advertised a tunnel refused by the gateway: %q", got)
			}
		}
	}
	delete(server.Origins, lan)
	if base := fallback(); base != "" {
		t.Fatalf("used unavailable LAN address %q", base)
	}
}
