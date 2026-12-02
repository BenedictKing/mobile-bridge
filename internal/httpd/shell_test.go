package httpd

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type shellTestBridge struct {
	SessionBridge
	cwd string
}

func (b *shellTestBridge) ForHost(string) (SessionBridge, error) { return b, nil }

func (b *shellTestBridge) View(string) any {
	view := jsoncompat.NewObject()
	view.Set("cwd", b.cwd)
	return view
}

func shellRouteServer(t *testing.T, cwd string) (*Server, string, string) {
	t.Helper()
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.Bridge = &shellTestBridge{SessionBridge: NewScriptedBridge(), cwd: cwd}
	return server, token, csrf
}

func TestShellRouteExecutesInSessionDirectoryAndReturnsFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	cwd := t.TempDir()
	server, token, csrf := shellRouteServer(t, cwd)
	body, _ := json.Marshal(map[string]string{"command": `printf 'out:%s' "$PWD"; printf 'err:<&>' >&2; exit 7`})
	response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/thread/shell?host=local", string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var result struct {
		Command  string `json:"command"`
		Cwd      string `json:"cwd"`
		ExitCode int    `json:"exitCode"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Cwd != cwd || result.Stdout != "out:"+cwd || result.Stderr != "err:<&>" || result.ExitCode != 7 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Command == "" {
		t.Fatal("the original command must be preserved for the follow-up prompt")
	}
}

func TestShellRouteRejectsMissingInputAndDirectory(t *testing.T) {
	server, token, csrf := shellRouteServer(t, "")
	for _, test := range []struct {
		name string
		cwd  string
		body string
		want int
	}{
		{name: "empty", cwd: t.TempDir(), body: `{"command":"  "}`, want: http.StatusBadRequest},
		{name: "too long", cwd: t.TempDir(), body: `{"command":"` + strings.Repeat("x", shellCommandLimit+1) + `"}`, want: http.StatusBadRequest},
		{name: "no cwd", body: `{"command":"pwd"}`, want: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			server.Bridge = &shellTestBridge{SessionBridge: NewScriptedBridge(), cwd: test.cwd}
			response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/thread/shell?host=local", test.body)
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%s", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestShellBufferKeepsPrefixAndReportsTruncation(t *testing.T) {
	buffer := &shellBuffer{limit: 4}
	if n, err := buffer.Write([]byte("abcdef")); n != 6 || err != nil {
		t.Fatalf("write n=%d err=%v", n, err)
	}
	if n, err := buffer.Write([]byte("z")); n != 1 || err != nil {
		t.Fatalf("discard n=%d err=%v", n, err)
	}
	if buffer.buffer.String() != "abcd" || !buffer.truncated {
		t.Fatalf("buffer=%q truncated=%v", buffer.buffer.String(), buffer.truncated)
	}
}
