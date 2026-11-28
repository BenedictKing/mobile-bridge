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

func TestACPHistoryAdaptersStayBehindGatewayComposition(t *testing.T) {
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
	files := rootGoFiles(t, root)
	for _, directory := range []string{"cmd", "internal"} {
		files = append(files, sourceGoFiles(t, filepath.Join(root, directory))...)
	}

	violations := []string{}
	for _, path := range files {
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
			if _, isAdapter := adapterPaths[importer]; isAdapter &&
				strings.HasPrefix(dependency, internalPrefix) {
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

func rootGoFiles(t *testing.T, root string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "*.go"))
	if err != nil {
		t.Fatalf("查找根 Go 文件失败: %v", err)
	}
	return files
}

func sourceGoFiles(t *testing.T, root string) []string {
	t.Helper()
	files := []string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && path != root &&
			(entry.Name() == "testdata" || entry.Name() == "vendor") {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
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
