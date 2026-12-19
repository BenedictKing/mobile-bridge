package lifecycle

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// 模拟运行中的网关：按 200ms 轮询停止请求，看到同一记录后 Close。
func TestRequestStopWaitsForGracefulExit(t *testing.T) {
	dir := t.TempDir()
	controller, err := NewController(dir, os.Getpid(), "instance")
	if err != nil {
		t.Fatal(err)
	}
	if pid := RunningPID(dir); pid != os.Getpid() {
		t.Fatalf("RunningPID = %d", pid)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		for !controller.StopRequested() {
			time.Sleep(20 * time.Millisecond)
		}
		controller.Close()
	}()
	pid, err := RequestStop(dir, 5*time.Second)
	if err != nil || pid != os.Getpid() {
		t.Fatalf("stop: %d %v", pid, err)
	}
	<-exited
	for _, name := range []string{"gateway-control.json", "gateway.stop"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should be removed by Close", name)
		}
	}
	if pid := RunningPID(dir); pid != 0 {
		t.Fatalf("RunningPID after exit = %d", pid)
	}
}

func TestRequestStopWithoutLiveGateway(t *testing.T) {
	if _, err := RequestStop(t.TempDir(), time.Second); !errors.Is(err, ErrNoControlRecord) {
		t.Fatalf("missing record: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gateway-control.json"), []byte(`{"pid": 1, "token": ""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestStop(dir, time.Second); !errors.Is(err, ErrNoControlRecord) {
		t.Fatalf("invalid record: %v", err)
	}
	exited := exec.Command(os.Args[0], "-test.run=^$")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	stale := `{"pid": ` + strconv.Itoa(exited.Process.Pid) + `, "token": "t"}`
	if err := os.WriteFile(filepath.Join(dir, "gateway-control.json"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestStop(dir, time.Second); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stale record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gateway.stop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("no stop request should be written for an exited process")
	}
	if pid := RunningPID(dir); pid != 0 {
		t.Fatalf("RunningPID for stale record = %d", pid)
	}
}

// 网关不响应时按时限返回，不发信号。
func TestRequestStopTimesOut(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewController(dir, os.Getpid(), "instance"); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestStop(dir, 150*time.Millisecond); !errors.Is(err, ErrStopTimeout) {
		t.Fatalf("unresponsive gateway: %v", err)
	}
}
