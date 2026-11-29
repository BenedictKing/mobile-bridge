// Package tunnel owns the opt-in Quick Tunnel process used by the Go gateway.
// LAN service startup never depends on it: a tunnel failure is reflected in
// the local status files while the gateway remains reachable locally.
package tunnel

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// cloudflared prints the allocated origin on its own line in the startup banner.
var quickURL = regexp.MustCompile(`^(?:\S+ INF )?\|\s+(https://[a-z0-9-]+\.trycloudflare\.com)\s+\|\s*$`)
var connectionIndex = regexp.MustCompile(`\bconnIndex=\d+\b`)
var connectionLog = regexp.MustCompile(`^\S+ (?:INF|WRN|ERR) (Registered tunnel connection|Unregistered tunnel connection|Connection terminated|Retrying connection in|Serve tunnel error)\b`)

type Quick struct {
	Executable string
	DataDir    string
	Port       int

	mu   sync.Mutex
	stop context.CancelFunc
	done chan struct{}
	URL  string
}

func (q *Quick) Start() error {
	if q.Executable == "" {
		return errors.New("缺少 cloudflared，请查看外网访问配置")
	}
	if info, err := os.Stat(q.Executable); err != nil || info.IsDir() {
		return errors.New("找不到可运行的 cloudflared")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.done != nil {
		return nil
	}
	if err := os.MkdirAll(q.DataDir, 0o700); err != nil {
		return err
	}
	config := filepath.Join(q.DataDir, "cloudflared.yml")
	if err := os.WriteFile(config, []byte("{}\n"), 0o600); err != nil {
		return err
	}
	metrics := "127.0.0.1:0"
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, q.Executable, "tunnel", "--config", config, "--no-autoupdate", "--url", "http://127.0.0.1:"+itoa(q.Port), "--protocol", "http2", "--metrics", metrics, "--grace-period", "2s")
	command.Stdin = nil
	stdout, err := command.StdoutPipe()
	if err != nil {
		cancel()
		return err
	}
	// cloudflared 通常把域名和连接状态写到 stderr；两路日志按同一顺序读取。
	command.Stderr = command.Stdout
	if err := command.Start(); err != nil {
		cancel()
		return err
	}
	q.stop, q.done = cancel, make(chan struct{})
	q.URL = ""
	q.writeStatus("connecting", "正在建立临时 HTTPS 连接，局域网可独立使用。")
	go q.read(command, stdout, cancel)
	return nil
}

func (q *Quick) read(command *exec.Cmd, output io.Reader, cancel context.CancelFunc) {
	logPath := filepath.Join(q.DataDir, "tunnel.log")
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if logFile != nil {
		defer logFile.Close()
	}
	scanner := bufio.NewScanner(output)
	var address string
	connected := map[string]bool{}
	for scanner.Scan() {
		line := scanner.Text()
		if logFile != nil {
			_, _ = logFile.WriteString(line + "\n")
		}
		if match := quickURL.FindStringSubmatch(line); match != nil {
			if address != "" && address != match[1] {
				clear(connected)
			}
			address = match[1]
		}
		if match := connectionLog.FindStringSubmatch(line); match != nil {
			index := connectionIndex.FindString(line)
			if match[1] == "Registered tunnel connection" {
				connected[index] = true
			} else {
				delete(connected, index)
			}
		}
		readyURL := ""
		if len(connected) > 0 {
			readyURL = address
		}
		q.mu.Lock()
		if q.stop != nil && q.URL != readyURL {
			q.URL = readyURL
			if readyURL == "" {
				q.writeStatus("connecting", "正在重新建立临时 HTTPS 连接。")
			} else {
				_ = os.WriteFile(filepath.Join(q.DataDir, "外网地址.txt"), []byte(readyURL+"\n\n账号和密码与局域网网关相同。\n"), 0o600)
				q.writeStatus("ready", "临时 HTTPS 已连接。")
			}
		}
		q.mu.Unlock()
	}
	q.mu.Lock()
	q.URL = ""
	q.mu.Unlock()
	cancel()
	_ = command.Wait()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stop = nil
	q.writeStatus("stopped", "临时 HTTPS 已停止")
	close(q.done)
	q.done = nil
}

func (q *Quick) Close() {
	q.mu.Lock()
	stop, done := q.stop, q.done
	q.stop, q.URL = nil, ""
	q.mu.Unlock()
	if stop != nil {
		stop()
	}
	if done != nil {
		<-done
	}
}

func (q *Quick) CurrentURL() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.URL
}

func (q *Quick) writeStatus(state, message string) {
	value := jsoncompat.NewObject()
	value.Set("pid", jsoncompat.Num(os.Getpid()))
	value.Set("state", state)
	value.Set("message", message)
	_ = os.MkdirAll(q.DataDir, 0o700)
	_ = os.WriteFile(filepath.Join(q.DataDir, "cloudflare-status.json"), append(jsoncompat.EncodePythonIndent2(value), '\n'), 0o600)
}

func itoa(value int) string {
	if value < 0 {
		return "0"
	}
	const digits = "0123456789"
	if value == 0 {
		return "0"
	}
	buf := make([]byte, 0, 8)
	for value > 0 {
		buf = append([]byte{digits[value%10]}, buf...)
		value /= 10
	}
	return string(buf)
}
