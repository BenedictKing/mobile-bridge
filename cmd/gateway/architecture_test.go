package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestInternalPackageBoundaries(t *testing.T) {
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatalf("读取测试工作目录失败: %v", err)
	}
	root := filepath.Clean(filepath.Join(workingDirectory, "../.."))
	modulePath := readModulePath(t, root)
	internalPrefix := modulePath + "/internal/"
	compositionRoot := modulePath + "/cmd/gateway"
	adapterPaths := map[string]struct{}{}
	for _, name := range []string{
		"claude", "codebuddy", "dsh", "kimi", "mcode", "opencode", "zcode",
	} {
		packagePath := internalPrefix + name
		if info, err := os.Stat(filepath.Join(root, "internal", name)); err != nil || !info.IsDir() {
			t.Fatalf("ACP 历史适配器包不存在: %s", packagePath)
		}
		adapterPaths[packagePath] = struct{}{}
	}

	sharedPackages := map[string]struct{}{
		internalPrefix + "acpview":    {},
		internalPrefix + "agentmedia": {},
		internalPrefix + "jsoncompat": {},
		internalPrefix + "textutil":   {},
	}
	violations := []string{}
	for _, path := range sourceGoFiles(t, root) {
		relativeDirectory, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			t.Fatalf("解析源文件目录失败: %v", err)
		}
		importer := modulePath
		if relativeDirectory != "." {
			importer += "/" + filepath.ToSlash(relativeDirectory)
		}

		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("解析 Go imports 失败: %s: %v", path, err)
		}
		for _, spec := range parsed.Imports {
			dependency, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("解析 import 路径失败: %s: %v", path, err)
			}

			if _, isAdapter := adapterPaths[dependency]; isAdapter && importer != compositionRoot {
				violations = append(violations,
					importer+" imports "+dependency+" outside cmd/gateway")
			}
			if reason := packageDependencyViolation(internalPrefix, importer, dependency); reason != "" {
				violations = append(violations, reason)
			}
			inModule := dependency == modulePath || strings.HasPrefix(dependency, modulePath+"/")
			if _, isAdapter := adapterPaths[importer]; isAdapter && inModule {
				if _, isShared := sharedPackages[dependency]; !isShared {
					violations = append(violations,
						importer+" imports non-shared package "+dependency)
				}
			}
		}
	}

	sort.Strings(violations)
	for _, violation := range violations {
		t.Error(violation)
	}
}

func packageDependencyViolation(internalPrefix, importer, dependency string) string {
	if !strings.HasPrefix(dependency, internalPrefix) {
		return ""
	}
	dependencyName := strings.TrimPrefix(dependency, internalPrefix)
	if dependencyName == "httpd" {
		compositionRoot := strings.TrimSuffix(internalPrefix, "internal/") + "cmd/gateway"
		if importer == compositionRoot {
			return ""
		}
		return importer + " imports the HTTP boundary; only cmd/gateway may assemble it"
	}
	if !strings.HasPrefix(importer, internalPrefix) {
		return ""
	}
	importerName := strings.TrimPrefix(importer, internalPrefix)
	var allowed []string
	switch importerName {
	case "team":
		// textutil 是无依赖的展示文本清理；team 把成员结果压成纯文本预览时用它收掉回复指令。
		allowed = []string{"acpruntime", "atomicfile", "jsoncompat", "runnotification", "submission", "swarmeval", "textutil"}
	case "atomicfile", "jsoncompat", "textutil", "runnotification", "submission":
		allowed = []string{}
	case "model":
		allowed = []string{"jsoncompat", "textutil"}
	case "acpview":
		allowed = []string{"jsoncompat", "planstore", "textutil"}
	case "acpruntime":
		allowed = []string{"acp", "acpadapter", "acpview", "agentmedia", "atomicfile", "command", "jsoncompat", "planstore", "subagents", "textutil"}
	case "timeline":
		// textutil 是无依赖的展示文本清理（剥离提醒、模式标记），时间线作为展示层可直接复用。
		allowed = []string{"jsoncompat", "textutil"}
	case "command", "auth":
		allowed = []string{"jsoncompat"}
	default:
		return ""
	}
	for _, name := range allowed {
		if dependencyName == name {
			return ""
		}
	}
	return importer + " imports " + dependency + ": dependency is outside its package contract"
}

func TestPackageDependencyRules(t *testing.T) {
	const module = "example.test/project"
	const internal = module + "/internal/"
	const httpd = internal + "httpd"
	tests := []struct {
		importer, dependency string
		allowed              bool
	}{
		{module + "/cmd/gateway", httpd, true},
		{module + "/cmd/agent-host", httpd, false},
		{module, httpd, false},
		{module + "/extension", httpd, false},
		{internal + "cmd/gateway", httpd, false},
		{internal + "team", httpd, false},
		{internal + "team", internal + "service", false},
		{internal + "team", internal + "notifications", false},
		{internal + "team", internal + "uploads", false},
		{internal + "team", internal + "acpruntime", true},
		{internal + "team", internal + "runnotification", true},
		{internal + "team", internal + "submission", true},
		{internal + "team", internal + "textutil", true},
		{internal + "team", internal + "artifacts", false},
		{internal + "team", "github.com/google/uuid", true},
		{internal + "model", internal + "jsoncompat", true},
		{internal + "model", internal + "textutil", true},
		{internal + "acpview", internal + "planstore", true},
		{internal + "acpview", internal + "acpruntime", false},
		{internal + "acpruntime", internal + "acp", true},
		{internal + "acpruntime", internal + "acpadapter", true},
		{internal + "acpruntime", internal + "acpview", true},
		{internal + "acpruntime", internal + "planstore", true},
		{internal + "acpruntime", internal + "team", false},
		{internal + "acpruntime", internal + "acpagents", false},
		{internal + "command", internal + "jsoncompat", true},
		{internal + "auth", internal + "jsoncompat", true},
		{internal + "jsoncompat", "fmt", true},
		{internal + "jsoncompat", internal + "model", false},
		{internal + "timeline", internal + "model", false},
		{internal + "timeline", internal + "textutil", true},
		{internal + "command", internal + "textutil", false},
		{internal + "auth", internal + "command", false},
	}
	for _, tc := range tests {
		got := packageDependencyViolation(internal, tc.importer, tc.dependency)
		if (got == "") != tc.allowed {
			t.Errorf("%s imports %s: allowed=%t, got %q", tc.importer, tc.dependency, tc.allowed, got)
		}
	}
}

func readModulePath(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("读取 go.mod 失败: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			modulePath := strings.TrimSpace(strings.TrimPrefix(line, "module "))
			if unquoted, err := strconv.Unquote(modulePath); err == nil {
				modulePath = unquoted
			}
			return modulePath
		}
	}
	t.Fatal("go.mod 未声明 module")
	return ""
}

func sourceGoFiles(t *testing.T, root string) []string {
	t.Helper()
	files := []string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := entry.Name()
		if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if path == root {
				return nil
			}
			switch name {
			case "vendor", "testdata", "node_modules":
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			} else if !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		t.Fatalf("查找 Go 包文件失败: %s: %v", root, err)
	}
	return files
}
