package httpd

import "github.com/BenedictKing/mobile-bridge/internal/atomicfile"

// HTTP 账本保留“写入”和“替换”的错误阶段；调用方补充账本名称及协议错误类型。
func writeLedgerFile(path string, data []byte) (string, error) {
	err := atomicfile.Write(path, data)
	if err == nil {
		return "", nil
	}
	if atomicfile.IsRenameError(err) {
		return "替换", err
	}
	return "写入", err
}
