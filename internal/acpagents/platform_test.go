package acpagents

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMissingPlatformPackage 锁文件样式取自真实 npm 的输出：下载失败时锁文件仍列出平台包，
// 元数据请求失败时只剩父包 optionalDependencies 里的名字。
func TestMissingPlatformPackage(t *testing.T) {
	const parent = `"node_modules/sdk":{"optionalDependencies":{"sdk-darwin-arm64":"1","sdk-darwin-x64":"1","sdk-linux-x64":"1","sdk-linux-x64-musl":"1"}}`
	const variants = `,"node_modules/sdk-darwin-arm64":{"optional":true,"os":["darwin"],"cpu":["arm64"]}` +
		`,"node_modules/sdk-darwin-x64":{"optional":true,"os":["darwin"],"cpu":["x64"]}` +
		`,"node_modules/sdk-linux-x64":{"optional":true,"os":["linux"],"cpu":["x64"],"libc":["glibc"]}` +
		`,"node_modules/sdk-linux-x64-musl":{"optional":true,"os":["linux"],"cpu":["x64"],"libc":["musl"]}`
	sdk := "node_modules/sdk"
	for _, test := range []struct {
		name, lock    string
		present       []string
		platform, cpu string
		want          string
	}{
		{"完整", parent + variants, []string{sdk, "node_modules/sdk-darwin-arm64"}, "darwin", "arm64", ""},
		{"下载失败", parent + variants, []string{sdk}, "darwin", "arm64", "sdk-darwin-arm64"},
		{"元数据失败", parent, []string{sdk}, "darwin", "arm64", "sdk-darwin-arm64"},
		{"musl 主机只装 musl", parent + variants, []string{sdk, "node_modules/sdk-linux-x64-musl"}, "linux", "x64", ""},
		{"node 架构与网关不同", parent + variants, []string{sdk, "node_modules/sdk-darwin-x64"}, "darwin", "arm64", ""},
		{"本机平台没有对应包", parent + variants, []string{sdk}, "freebsd", "x64", ""},
		{"父包未安装", parent + variants, nil, "darwin", "arm64", ""},
		{"只限系统的附加包", `"node_modules/sdk":{"optionalDependencies":{"fsevents":"2"}},"node_modules/fsevents":{"optional":true,"os":["darwin"]}`,
			[]string{sdk}, "darwin", "arm64", ""},
		{"嵌套依赖", `"node_modules/a/node_modules/sdk":{"optionalDependencies":{"sdk-win32-x64":"1"}},"node_modules/a/node_modules/sdk-win32-x64":{"optional":true,"os":["win32"],"cpu":["x64"]}`,
			[]string{"node_modules/a/node_modules/sdk"}, "win32", "x64", "sdk-win32-x64"},
		{"前缀经过符号链接", `"../../private/tmp/x/node_modules/sdk":{"optionalDependencies":{"sdk-darwin-arm64":"1"}},"../../private/tmp/x/node_modules/sdk-darwin-arm64":{"optional":true,"os":["darwin"],"cpu":["arm64"]}`,
			[]string{sdk}, "darwin", "arm64", "sdk-darwin-arm64"},
	} {
		t.Run(test.name, func(t *testing.T) {
			prefix := t.TempDir()
			if err := os.WriteFile(filepath.Join(prefix, "package-lock.json"), []byte(`{"packages":{`+test.lock+`}}`), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, key := range test.present {
				dir := filepath.Join(prefix, filepath.FromSlash(key))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := missingPlatformPackageFor(prefix, test.platform, test.cpu); got != test.want {
				t.Fatalf("got %q want %q", got, test.want)
			}
		})
	}
	if got := missingPlatformPackageFor(t.TempDir(), "darwin", "arm64"); got != "" {
		t.Fatalf("没有锁文件时不下结论：%q", got)
	}
}

func TestNpmListAllows(t *testing.T) {
	for _, test := range []struct {
		list  []string
		value string
		want  bool
	}{
		{nil, "x64", true}, {[]string{"x64"}, "x64", true}, {[]string{"x64"}, "arm64", false},
		{[]string{"!win32"}, "darwin", true}, {[]string{"!win32"}, "win32", false}, {[]string{"any"}, "x64", true},
	} {
		if got := npmListAllows(test.list, test.value); got != test.want {
			t.Fatalf("%v %s: got %v", test.list, test.value, got)
		}
	}
}
