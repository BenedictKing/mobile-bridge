package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/artifacts"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestApplyDesktopDefaultsSeedsFirstRunConfig(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "gateway")
	applyDesktopDefaults(dataDir)
	raw, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		t.Fatalf("config.json missing: %v", err)
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		t.Fatalf("config.json invalid: %v", err)
	}
	authValue, ok := value.(*jsoncompat.Object).MustGet("auth").(*jsoncompat.Object)
	if !ok || authValue.MustGet("username") != "admin" || authValue.MustGet("mode") != "password" {
		t.Fatalf("missing first-run auth record: %s", raw)
	}
	if _, exists := authValue.Get("hash"); !exists {
		t.Fatal("first-run auth record has no password hash")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "首次登录.txt")); err != nil {
		t.Fatalf("first-run credential file missing: %v", err)
	}
}

func TestGatewayListenAddressesHonorsLanSelection(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(`{"lan":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := gatewayListenAddresses(dataDir); len(got) != 1 || got[0] != "127.0.0.1" {
		t.Fatalf("lan disabled addresses=%v", got)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(`{"lan":true,"localAccess":true,"lanAddresses":["192.0.2.10","192.0.2.10"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := gatewayListenAddresses(dataDir)
	if len(got) != 2 || got[0] != "127.0.0.1" || got[1] != "192.0.2.10" {
		t.Fatalf("selected addresses=%v", got)
	}
}

func TestGatewayLANDiscoveryDefaultsOffAndHonorsOverrides(t *testing.T) {
	dataDir := t.TempDir()
	if gatewayLANDiscovery(dataDir) {
		t.Fatal("discovery must default to off")
	}
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(`{"lan":true,"lanDiscovery":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !gatewayLANDiscovery(dataDir) {
		t.Fatal("desktop config did not enable discovery")
	}
	t.Setenv("GATEWAY_LAN_DISCOVERY", "0")
	if gatewayLANDiscovery(dataDir) {
		t.Fatal("environment override did not disable discovery")
	}
	t.Setenv("GATEWAY_LAN_DISCOVERY", "1")
	if !gatewayLANDiscovery(dataDir) {
		t.Fatal("environment override did not enable discovery")
	}
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(`{"lan":false,"lanDiscovery":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_LAN_DISCOVERY", "")
	if gatewayLANDiscovery(dataDir) {
		t.Fatal("discovery must follow LAN disable")
	}
}

func TestDesktopDataDirDefaultsToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GATEWAY_DATA_DIR", "")
	if got := desktopDataDir(nil); got != filepath.Join(home, ".mobile-bridge") {
		t.Fatalf("default data dir = %s", got)
	}
	t.Setenv("GATEWAY_DATA_DIR", "from-env")
	if got := desktopDataDir([]string{"--data-dir", "from-flag"}); got != "from-flag" {
		t.Fatalf("flag must win: %s", got)
	}
	if got := desktopDataDir(nil); got != "from-env" {
		t.Fatalf("env must win over the default: %s", got)
	}
}

func TestRunStopExitCodes(t *testing.T) {
	if code := runStop([]string{"--port", "1"}); code != 2 {
		t.Fatalf("unknown flag exit = %d", code)
	}
	if code := runStop([]string{"--data-dir", t.TempDir()}); code != 1 {
		t.Fatalf("no control record exit = %d", code)
	}
}

func TestClassifyArgsHelpVariantsAndUnknownRejected(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"serve", "--help"}, {"snapshot", "-h"}} {
		help, action, _, err := classifyArgs(args)
		if !help || err != nil || action != "" {
			t.Fatalf("args=%v help=%v action=%q err=%v", args, help, action, err)
		}
	}
	// Bare invocation keeps the serve default.
	if help, action, _, err := classifyArgs(nil); help || action != "" || err != nil {
		t.Fatalf("bare help=%v action=%q err=%v", help, action, err)
	}
	help, action, rest, err := classifyArgs([]string{"serve", "--data-dir", "X"})
	if help || err != nil || action != "serve" || len(rest) != 2 {
		t.Fatalf("serve help=%v action=%q rest=%v err=%v", help, action, rest, err)
	}
	if _, action, rest, err := classifyArgs([]string{"stop", "--data-dir", "X"}); err != nil || action != "stop" || len(rest) != 2 {
		t.Fatalf("stop action=%q rest=%v err=%v", action, rest, err)
	}
	for _, args := range [][]string{{"frobnicate"}, {"--data-dir", "X"}} {
		if _, _, _, err := classifyArgs(args); err == nil {
			t.Fatalf("args=%v must be rejected", args)
		}
	}
}

func TestApplyServeFlagsRejectsUnknownAndMissingValue(t *testing.T) {
	if err := applyServeFlags([]string{"--port", "9000"}); err != nil {
		t.Fatalf("valid pair rejected: %v", err)
	}
	if err := applyServeFlags([]string{"--wat", "1"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
	if err := applyServeFlags([]string{"--port"}); err == nil {
		t.Fatal("missing value accepted")
	}
}

func TestClaudeTranscriptFollowsExternalUpdatesAfterAttach(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	script := `import json,sys
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id")
 if method == "initialize": result={"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"fake"},"authMethods":[]}
 elif method == "session/load": result={"sessionId":m.get("params",{}).get("sessionId")}
 else: result={}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
	agent := filepath.Join(t.TempDir(), "agent.py")
	if err := os.WriteFile(agent, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	const sessionID = "claude-external-update"
	transcript := filepath.Join(root, "project", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	initial := `{"type":"user","cwd":"/work","message":{"role":"user","content":"第一问"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"第一条回复"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := acpruntime.NewCommand([]string{python, "-u", agent})
	manager.Kind = "claude"
	manager.NativeInterval = time.Hour
	configureClaudeTranscript(manager, root, "")
	defer manager.Close()
	if _, err := manager.OpenHistory(sessionID, "/work"); err != nil {
		t.Fatal(err)
	}
	live, err := manager.Attach(sessionID, "/work", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if live.ReadOnly() {
		t.Fatal("attach left the session read-only")
	}
	file, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	update := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"CLI 后续回复"}]}}` + "\n"
	if _, err := file.WriteString(update); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	live.RefreshNative()
	if encoded := string(jsoncompat.EncodeCompact(live.Snapshot())); !strings.Contains(encoded, "CLI 后续回复") {
		t.Fatalf("attached view did not follow transcript: %s", encoded)
	}
}

func TestTrustedOriginsFromConfigAndDesktopConnections(t *testing.T) {
	dataDir := t.TempDir()
	config := `{"origins":["https://stored.example"],"connections":[` +
		`{"id":"a","enabled":true,"accessMode":"cloudflare","publicUrl":"https://a.example"},` +
		`{"id":"b","enabled":false,"accessMode":"cloudflare","publicUrl":"https://b.example"},` +
		`{"id":"c","enabled":true,"accessMode":"nas","publicUrl":"https://c.example"},` +
		`{"id":"d","enabled":true,"accessMode":"quick","publicUrl":"https://d.example"}]}`
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	managed := jsoncompat.NewObject()
	managed.Set("id", "e")
	managed.Set("enabled", true)
	managed.Set("accessMode", "server")
	managed.Set("publicUrl", "https://e.example")
	connections := &jsoncompat.Array{}
	connections.Items = append(connections.Items, managed)
	preferences := jsoncompat.NewObject()
	preferences.Set("connections", connections)

	got := trustedOrigins(dataDir, preferences)
	want := []string{"https://stored.example", "https://a.example", "https://c.example", "https://e.example"}
	if len(got) != len(want) {
		t.Fatalf("origins=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("origins=%v want=%v", got, want)
		}
	}
}

func TestTeamReconcileIntervalFromEnv(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{"未设置回默认", "", 60 * time.Second},
		{"正整数秒", "5", 5 * time.Second},
		{"非法值回默认", "abc", 60 * time.Second},
		{"零回默认", "0", 60 * time.Second},
		{"负数回默认", "-3", 60 * time.Second},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			getenv := func(key string) string {
				if key == "GATEWAY_TEAM_RECONCILE_SECONDS" {
					return testCase.raw
				}
				return ""
			}
			if got := teamReconcileIntervalFromEnv(getenv); got != testCase.want {
				t.Fatalf("间隔应为 %v，实际 %v", testCase.want, got)
			}
		})
	}
}

func writeDirectTestCertificate(t *testing.T, dataDir string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "lan.bridge.example"},
		DNSNames: []string{"lan.bridge.example"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	privateKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(filepath.Join(dataDir, "direct.crt"), cert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "direct.key"), privateKey, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDirectSettings(t *testing.T) {
	dataDir := t.TempDir()
	writeDirectTestCertificate(t, dataDir)
	config := `{"direct":{"publicUrl":"https://bridge.example","url":"https://lan.bridge.example:8788/","certFile":"direct.crt","keyFile":"direct.key"}}`
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := loadDirectSettings(dataDir, desktopPreferences(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	if settings == nil || settings.publicOrigin != "https://bridge.example" || settings.directOrigin != "https://lan.bridge.example:8788" || settings.port != 8788 || len(settings.certificate.Certificate) == 0 {
		t.Fatalf("settings=%+v", settings)
	}
}

func TestLoadDirectSettingsRejectsInvalidConfiguration(t *testing.T) {
	dataDir := t.TempDir()
	for _, direct := range []string{
		`{"publicUrl":"http://bridge.example","url":"https://lan.bridge.example:8788","certFile":"a","keyFile":"b"}`,
		`{"publicUrl":"https://bridge.example","url":"https://bridge.example","certFile":"a","keyFile":"b"}`,
		`{"publicUrl":"https://bridge.example","url":"https://lan.bridge.example/path","certFile":"a","keyFile":"b"}`,
		`{"publicUrl":"https://bridge.example","url":"https://lan.bridge.example:8788","certFile":"missing.crt","keyFile":"missing.key"}`,
	} {
		config := fmt.Sprintf(`{"direct":%s}`, direct)
		if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		if settings, err := loadDirectSettings(dataDir, desktopPreferences(dataDir)); err == nil || settings != nil {
			t.Fatalf("invalid config accepted: %s", direct)
		}
	}
}

func TestGatewayDynamicLANAndCurrentHost(t *testing.T) {
	dataDir := t.TempDir()
	if !gatewayDynamicLAN(dataDir) {
		t.Fatal("default LAN should follow interface changes")
	}
	if !gatewayCurrentHost(dataDir, 8787, "127.0.0.1:8787") || gatewayCurrentHost(dataDir, 8787, "192.0.2.10:8787") {
		t.Fatal("default host validation does not match current addresses")
	}
	config := `{"lan":true,"localAccess":true,"lanAddresses":["192.0.2.10"]}`
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if gatewayDynamicLAN(dataDir) {
		t.Fatal("explicit addresses must keep static listeners")
	}
	if !gatewayCurrentHost(dataDir, 8787, "192.0.2.10:8787") || gatewayCurrentHost(dataDir, 8787, "192.0.2.10:9999") {
		t.Fatal("explicit host or port validation failed")
	}
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(`{"lan":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if gatewayDynamicLAN(dataDir) {
		t.Fatal("disabled LAN must not use wildcard listener")
	}
}

func TestGatewayNativeCandidatesExcludeLoopback(t *testing.T) {
	dataDir := t.TempDir()
	config := `{"lan":true,"localAccess":true,"lanAddresses":["127.0.0.1","192.0.2.10","::1"]}`
	if err := os.WriteFile(filepath.Join(dataDir, "desktop.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	candidates := gatewayNativeCandidates(dataDir, 8787)
	if len(candidates) != 1 || candidates[0] != "http://192.0.2.10:8787" {
		t.Fatalf("candidates=%v", candidates)
	}
}

func TestClaudeArtifactRootsFollowsConfigDir(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	roots := claudeArtifactRoots("/srv/my_app.v2")
	want := filepath.Join(config, "projects", "-srv-my-app-v2", "memory")
	if len(roots) != 1 || roots[0] != want {
		t.Fatalf("roots=%v want [%s]", roots, want)
	}
	if roots := claudeArtifactRoots(""); roots != nil {
		t.Fatalf("empty cwd roots=%v", roots)
	}
}

func TestSessionArtifactRootsServeTempScreenshots(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	shot := filepath.Join(temp, "team-review", "01-team-chat.png")
	if err := os.MkdirAll(filepath.Dir(shot), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shot, []byte("\x89PNG\r\n\x1a\nshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := `{"cwd":"","turns":[{"id":"t1","messages":[{"id":"m1","role":"assistant","text":"![截图](` + shot + `)"}]}]}`
	value, err := jsoncompat.Unmarshal([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	view := value.(*jsoncompat.Object)
	cwd := t.TempDir()
	if files := artifacts.Collect(view, cwd); len(files) != 0 {
		t.Fatalf("temp file outside default roots collected: %v", files)
	}
	files := artifacts.Collect(view, cwd, sessionArtifactRoots(cwd)...)
	if len(files) != 1 {
		t.Fatalf("temp screenshot not collected: %v", files)
	}
	for _, entry := range files {
		if !entry.Image || entry.Reference != shot {
			t.Fatalf("entry=%+v", entry)
		}
	}
	if filepath.Separator == '/' {
		roots := sessionArtifactRoots(cwd)
		found := false
		for _, root := range roots {
			found = found || root == "/tmp"
		}
		if !found {
			t.Fatalf("roots=%v missing /tmp", roots)
		}
	}
}
