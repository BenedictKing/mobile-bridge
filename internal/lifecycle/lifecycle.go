// Package lifecycle is the Go port of bridge/lifecycle.py's control-file
// protocol: the cooperative stop record, its ASCII JSON serialization and the
// pairing response files. Byte parity with Python is enforced against
// conformance/lifecycle goldens.
package lifecycle

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// ProcessAlive reports whether pid names a running process.
func ProcessAlive(pid int) bool { return pid > 0 && processAlive(pid) }

type Controller struct {
	DataDir string
	Record  *jsoncompat.Object
	Path    string
	Request string
}

func NewController(dataDir string, pid int, instanceID string) (*Controller, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	record := ControlRecord(pid, randomToken(), ".pairing-go", instanceID, false, false, false, false)
	controller := &Controller{DataDir: dataDir, Record: record, Path: filepath.Join(dataDir, "gateway-control.json"), Request: filepath.Join(dataDir, "gateway.stop")}
	if err := os.WriteFile(controller.Path, DumpASCII(record), 0o600); err != nil {
		return nil, err
	}
	return controller, nil
}

func (c *Controller) StopRequested() bool {
	raw, err := os.ReadFile(c.Request)
	if err != nil {
		return false
	}
	value := ParseRecord(string(raw))
	return string(jsoncompat.EncodeCompact(value)) == string(jsoncompat.EncodeCompact(c.Record))
}

func (c *Controller) Close() {
	for _, path := range []string{c.Request, c.Path} {
		if raw, err := os.ReadFile(path); err == nil && string(jsoncompat.EncodeCompact(ParseRecord(string(raw)))) == string(jsoncompat.EncodeCompact(c.Record)) {
			_ = os.Remove(path)
		}
	}
}

func randomToken() string { return strconv.FormatInt(time.Now().UnixNano(), 16) }

// ErrNoControlRecord mirrors request_stop's refusal message; it never kills a
// PID that may have been reused.
var ErrNoControlRecord = errors.New(
	"No gateway control record; use Ctrl+C in its terminal if it is running.")

// ControlRecord builds the gateway-control.json payload with Python's key
// order: pid, token, then the start() update sequence.
func ControlRecord(pid int, token, pairingDir string, instanceID any,
	deviceManagement, accountsManagement, accountManagement, notificationManagement bool) *jsoncompat.Object {
	record := jsoncompat.NewObject()
	record.Set("pid", jsoncompat.Num(pid))
	record.Set("token", token)
	record.Set("pairingDir", pairingDir)
	record.Set("instanceId", instanceID)
	record.Set("deviceManagement", deviceManagement)
	record.Set("accountsManagement", accountsManagement)
	record.Set("accountManagement", accountManagement)
	record.Set("notificationManagement", notificationManagement)
	return record
}

// DumpASCII serializes control and pairing files: json.dumps defaults with
// ensure_ascii=True.
func DumpASCII(value any) []byte { return jsoncompat.EncodePythonDefaultASCII(value) }

// StopRequestValid mirrors request_stop's record guard. Like Python, a bool
// pid counts as an int (isinstance(True, int)).
func StopRequestValid(record any) error {
	object, ok := record.(*jsoncompat.Object)
	if !ok {
		return ErrNoControlRecord
	}
	pidValid := false
	switch pid := object.MustGet("pid").(type) {
	case json.Number:
		_, err := strconv.Atoi(pid.String())
		pidValid = err == nil
	case bool:
		pidValid = true
	}
	if !pidValid || !jsoncompat.Truthy(object.MustGet("token")) {
		return ErrNoControlRecord
	}
	return nil
}

// ParseRecord mirrors read_record: any parse failure yields nil.
func ParseRecord(text string) any {
	value, err := jsoncompat.Unmarshal([]byte(text))
	if err != nil {
		return nil
	}
	return value
}

// ErrNotRunning 表示控制记录残留但记录里的进程已经退出（崩溃或被强杀）。
var ErrNotRunning = errors.New("网关未在运行（控制记录残留，进程已退出）")

// ErrStopTimeout 表示已写入停止请求，但网关没有在时限内退出。
var ErrStopTimeout = errors.New("已请求停止，但网关未在时限内退出")

// recordPID 取控制记录里的整数 pid；布尔 pid 等无法识别时为 0。
func recordPID(record any) int {
	object, _ := record.(*jsoncompat.Object)
	if object == nil {
		return 0
	}
	number, _ := object.MustGet("pid").(json.Number)
	pid, err := strconv.Atoi(number.String())
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// RunningPID 返回 dataDir 控制记录中仍存活的网关 pid；没有记录、记录无效
// 或进程已退出时返回 0。
func RunningPID(dataDir string) int {
	raw, err := os.ReadFile(filepath.Join(dataDir, "gateway-control.json"))
	if err != nil {
		return 0
	}
	if pid := recordPID(ParseRecord(string(raw))); pid != 0 && processAlive(pid) {
		return pid
	}
	return 0
}

// RequestStop 是 request_stop 的命令行版：校验控制记录后写入 gateway.stop，
// 运行中的网关轮询到同一记录即优雅退出，Close 时删掉控制记录。等到控制
// 记录消失或进程退出为止，返回被停止的 pid（无法识别时为 0）。从不发信号，
// 避免误杀复用了该 pid 的其他进程。
func RequestStop(dataDir string, timeout time.Duration) (int, error) {
	control := filepath.Join(dataDir, "gateway-control.json")
	raw, err := os.ReadFile(control)
	if err != nil {
		return 0, ErrNoControlRecord
	}
	record := ParseRecord(string(raw))
	if err := StopRequestValid(record); err != nil {
		return 0, err
	}
	pid := recordPID(record)
	if pid != 0 && !processAlive(pid) {
		return pid, ErrNotRunning
	}
	if err := os.WriteFile(filepath.Join(dataDir, "gateway.stop"), DumpASCII(record), 0o600); err != nil {
		return pid, err
	}
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(control); errors.Is(err, os.ErrNotExist) || (pid != 0 && !processAlive(pid)) {
			return pid, nil
		}
	}
	return pid, ErrStopTimeout
}
