package acpagents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadVersionConfigCreatesDefaultFile(t *testing.T) {
	dir := t.TempDir()
	config := LoadVersionConfig(dir)
	if !config.Created || config.Err != nil {
		t.Fatalf("缺文件应创建默认配置：%+v", config)
	}
	for kind := range ManagedPackages {
		if config.Specs[kind] != DefaultVersionSpec {
			t.Fatalf("%s 默认应为 latest：%v", kind, config.Specs)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, VersionsFileName))
	if err != nil || !strings.Contains(string(raw), `"claude": "latest"`) || !strings.Contains(string(raw), "manual") {
		t.Fatalf("默认文件内容：%s %v", raw, err)
	}
	if again := LoadVersionConfig(dir); again.Created || again.Err != nil || again.Specs["dsh"] != DefaultVersionSpec {
		t.Fatalf("再次读取不应重建：%+v", again)
	}
}

func TestLoadVersionConfigValidatesEntries(t *testing.T) {
	dir := t.TempDir()
	body := `{"agents":{"claude":"0.118.1","dsh":"file:../evil","zcode":"manual","claud":"latest"}}`
	if err := os.WriteFile(filepath.Join(dir, VersionsFileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	config := LoadVersionConfig(dir)
	if config.Err != nil || config.Specs["claude"] != "0.118.1" || config.Specs["zcode"] != ManualVersionSpec {
		t.Fatalf("合法项应生效：%+v", config)
	}
	if _, ok := config.Specs["dsh"]; ok || !strings.Contains(config.Problems["dsh"], "无效") {
		t.Fatalf("非法版本应拒绝：%+v", config)
	}
	if len(config.Unknown) != 1 || config.Unknown[0] != "claud" {
		t.Fatalf("应报告未知 Agent：%v", config.Unknown)
	}
	wrapper := newManagedWrapper(t.TempDir(), ManagedPackages["dsh"], "dsh-acp")
	config.Apply("dsh", wrapper)
	if status := wrapper.Status(); status.State != "failed" || status.Wanted != ManualVersionSpec {
		t.Fatalf("非法项应转为不自动更新并提示：%+v", status)
	}
}

func TestLoadVersionConfigMalformedFileDisablesUpdates(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, VersionsFileName), []byte(`{"agents":`), 0o644); err != nil {
		t.Fatal(err)
	}
	config := LoadVersionConfig(dir)
	if config.Err == nil || !strings.Contains(config.Err.Error(), "格式错误") {
		t.Fatalf("坏文件应报错：%+v", config)
	}
	wrapper := newManagedWrapper(t.TempDir(), ManagedPackages["claude"], "claude-agent-acp")
	config.Apply("claude", wrapper)
	if wrapper.currentSpec() != ManualVersionSpec {
		t.Fatal("坏文件不得按 latest 自动升级")
	}
}

func TestValidVersionSpec(t *testing.T) {
	for _, spec := range []string{"latest", "next", "manual", "0.118.1", "1.0.0-beta.2"} {
		if !ValidVersionSpec(spec) {
			t.Fatalf("%s 应合法", spec)
		}
	}
	for _, spec := range []string{"^1.0.0", "file:x", "git+https://x", "-v", "1.0", "../x", ""} {
		if ValidVersionSpec(spec) {
			t.Fatalf("%s 应非法", spec)
		}
	}
}
