package httpd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLedgerWriteErrorStages(t *testing.T) {
	for _, ledger := range []struct {
		label string
		save  func(string) error
	}{
		{"会话状态", func(p string) error { return (&activityStore{path: p}).saveLocked(nil) }},
		{"创建账本", func(p string) error { return (&creations{path: p}).saveLocked() }},
		{"目标命令账本", func(p string) error { return (&goalLedger{path: p}).saveLocked() }},
		{"提交账本", func(p string) error { return (&submissions{path: p}).saveLocked() }},
	} {
		t.Run(ledger.label, func(t *testing.T) {
			dir := t.TempDir()
			for _, tc := range []struct{ path, stage string }{
				{filepath.Join(dir, "missing", "ledger"), "写入"}, {dir, "替换"},
			} {
				err := ledger.save(tc.path)
				if err == nil || !strings.HasPrefix(err.Error(), ledger.label+tc.stage+"失败: ") {
					t.Fatalf("expected %s error from %s: %v", tc.stage, ledger.label, err)
				}
				var link *os.LinkError
				if tc.stage == "写入" && !errors.Is(err, os.ErrNotExist) ||
					tc.stage == "替换" && (!errors.As(err, &link) || link.Op != "rename") {
					t.Fatalf("lost original cause: %v", err)
				}
				if ledger.label == "提交账本" && !isQueueStoreError(err) {
					t.Fatalf("lost queue storage error type: %v", err)
				}
			}
		})
	}
}
