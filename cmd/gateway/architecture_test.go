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
	if !strings.HasPrefix(importer, internalPrefix) || !strings.HasPrefix(dependency, internalPrefix) {
		return ""
	}
	importerName := strings.TrimPrefix(importer, internalPrefix)
	dependencyName := strings.TrimPrefix(dependency, internalPrefix)
	if dependencyName == "httpd" {
		if importerName == "cmd/gateway" {
			return ""
		}
		return importer + " imports the HTTP boundary; only cmd/gateway may assemble it"
	}
	var allowed []string
	switch importerName {
	case "team":
		allowed = []string{"acpruntime", "atomicfile", "jsoncompat", "runnotification", "submission", "swarmeval"}
	case "atomicfile", "jsoncompat", "textutil", "runnotification", "submission":
		allowed = []string{}
	case "model":
		allowed = []string{"jsoncompat", "textutil"}
	case "timeline", "command", "auth":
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

func TestTeamDependencyBoundary(t *testing.T) {
	const prefix = "example/internal/"
	for _, name := range []string{"httpd", "service", "notifications", "model", "uploads"} {
		if violation := packageDependencyViolation(prefix, prefix+"team", prefix+name); violation == "" {
			t.Errorf("internal/team import of %s must be rejected", name)
		}
	}
	for _, name := range []string{"acpruntime", "runnotification", "submission"} {
		if violation := packageDependencyViolation(prefix, prefix+"team", prefix+name); violation != "" {
			t.Errorf("internal/team import of %s is allowed: %s", name, violation)
		}
	}
	if violation := packageDependencyViolation(prefix, prefix+"team", "github.com/google/uuid"); violation != "" {
		t.Fatalf("external import should be handled by Go module contracts: %s", violation)
	}
	for _, boundary := range []struct{ importer, dependency string }{
		{"model", "jsoncompat"},
		{"model", "textutil"},
		{"command", "jsoncompat"},
		{"auth", "jsoncompat"},
		{"cmd/gateway", "httpd"},
	} {
		if violation := packageDependencyViolation(prefix, prefix+boundary.importer, prefix+boundary.dependency); violation != "" {
			t.Errorf("%s may import %s: %s", boundary.importer, boundary.dependency, violation)
		}
	}
	for _, importer := range []string{"jsoncompat", "httpd"} {
		if violation := packageDependencyViolation(prefix, prefix+importer, "fmt"); violation != "" {
			t.Errorf("%s may import standard library packages: %s", importer, violation)
		}
	}
	if violation := packageDependencyViolation(prefix, prefix+"httpd", "github.com/google/uuid"); violation != "" {
		t.Fatalf("HTTP package may import external modules: %s", violation)
	}
	for _, boundary := range []struct{ importer, dependency string }{
		{"jsoncompat", "model"},
		{"textutil", "httpd"},
		{"model", "httpd"},
		{"timeline", "model"},
		{"command", "httpd"},
		{"auth", "command"},
		{"team", "httpd"},
	} {
		if violation := packageDependencyViolation(prefix, prefix+boundary.importer, prefix+boundary.dependency); violation == "" {
			t.Errorf("%s import of %s must be rejected", boundary.importer, boundary.dependency)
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
