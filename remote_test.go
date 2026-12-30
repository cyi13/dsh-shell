package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cyi13/dsh-shell/internal/config"
)

func TestEntryResult(t *testing.T) {
	for _, tc := range []struct {
		code             int
		key, value, want string
		failed           bool
	}{
		{401, "WWW-Authenticate", "Basic", "身份认证", false},
		{401, "", "", "", false},
		{302, "Location", "/login", "未跟随", false},
		{403, "", "", "被拒绝", true},
		{502, "", "", "后端", true},
		{503, "", "", "后端", true},
		{504, "", "", "后端", true},
	} {
		r := &http.Response{StatusCode: tc.code, Header: make(http.Header)}
		if tc.key != "" {
			r.Header.Set(tc.key, tc.value)
		}
		msg, err := entryResult(r)
		if (err != nil) != tc.failed {
			t.Fatal(tc.code)
		}
		if err != nil {
			msg = err.Error()
		}
		if !strings.Contains(msg, tc.want) || (tc.want == "" && msg != "") {
			t.Fatal(tc.code, msg)
		}
	}
}

func TestRemoteNetworkError(t *testing.T) {
	for err, want := range map[error]string{
		&net.DNSError{}:                     "DNS",
		&tls.CertificateVerificationError{}: "证书",
		tls.RecordHeaderError{}:             "握手",
		context.DeadlineExceeded:            "超时",
	} {
		if !strings.Contains(remoteNetworkError(err).Error(), want) {
			t.Fatal(want)
		}
	}
}

func TestRemoteArgs(t *testing.T) {
	c := config.Default()
	c.ExtraArgs = []string{"--other"}
	if c.Remote.Enabled || c.Remote.Mode != "ssh" || len(c.Args()) != 1 {
		t.Fatal("默认应禁用")
	}
	r := &c.Remote
	r.Enabled = true
	r.Domain = "dsh.example.com"
	r.SSH.Host = "relay"
	if r.Validate() != nil || !slices.Equal(c.Args(), []string{"--other", "--trusted-host", r.Domain}) || len(c.ExtraArgs) != 1 {
		t.Fatal("启动参数")
	}
	args := tunnelArgs(r.SSH, 3081)
	if !slices.Contains(args, "127.0.0.1:13080:127.0.0.1:3081") {
		t.Fatal("转发目标")
	}
	for _, opt := range []string{"ConnectTimeout=10", "ConnectionAttempts=1", "ServerAliveInterval=15", "ServerAliveCountMax=3"} {
		if !slices.Contains(args, opt) {
			t.Fatalf("缺少 SSH 参数 %s: %v", opt, args)
		}
	}
	r.SSH.Host = "-oProxyCommand=bad"
	if r.Validate() == nil {
		t.Fatal("拒绝 SSH 选项")
	}
	r.Mode = "proxy"
	if r.Validate() != nil {
		t.Fatal("外部代理不需要 SSH")
	}
	r.Domain = "https://example.com/path"
	if r.Validate() == nil {
		t.Fatal("拒绝路径")
	}
}
func TestSSHHosts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if err := os.Mkdir(filepath.Join(dir, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".ssh", "config"), []byte("Host one two # comment\n HostName hidden\nHost * !skip\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &ShellService{}
	if h, e := s.SSHHosts(); e != nil || !slices.Equal(h, []string{"one", "two"}) {
		t.Fatal("SSH 别名")
	}
}

func TestTunnelDiagnostic(t *testing.T) {
	for msg, want := range map[string]string{
		"Error: remote port forwarding failed for listen port 13080": "端口绑定失败",
		"Permission denied (publickey).":                             "身份认证失败",
		"Connection timed out":                                       "超时",
		"Network is unreachable":                                     "不可达",
		"unknown":                                                    "SSH 断开",
	} {
		var d tunnelDiagnostic
		d.Write([]byte("warning\nprivate-host: " + msg[:3]))
		d.Write([]byte(msg[3:]))
		if got := d.status(); !strings.Contains(got, want) || strings.Contains(got, "private-host") {
			t.Fatal(got)
		}
	}
}

func TestRemoteStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\necho DSH_READY\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &remoteManager{}
	m.cancel = cancel
	m.done = make(chan struct{})
	go m.run(ctx, config.SSH{Host: "relay", RemotePort: 13080}, 3080, m.done)
	deadline := time.After(3 * time.Second)
	for m.status.Load() != "隧道已连接" {
		select {
		case <-deadline:
			t.Fatal("未就绪")
		case <-time.After(time.Millisecond):
		}
	}
	m.stop()
	if m.cancel != nil {
		t.Fatal("未停止")
	}
}

func TestRemoteReadyTimeoutAndRecover(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	oldReady, oldRetry := tunnelReadyTimeout, tunnelRetryDelay
	tunnelReadyTimeout = 300 * time.Millisecond
	tunnelRetryDelay = 50 * time.Millisecond
	t.Cleanup(func() {
		tunnelReadyTimeout = oldReady
		tunnelRetryDelay = oldRetry
	})

	dir := t.TempDir()
	marker := filepath.Join(dir, "attempt")
	// 第一次模拟 TUN 假握手后卡死不输出 DSH_READY；第二次正常就绪。
	script := "#!/bin/sh\nif [ ! -f '" + marker + "' ]; then\n  touch '" + marker + "'\n  exec sleep 30\nfi\necho DSH_READY\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &remoteManager{}
	m.cancel = cancel
	m.done = make(chan struct{})
	go m.run(ctx, config.SSH{Host: "relay", RemotePort: 13080}, 3080, m.done)

	sawTimeout := false
	deadline := time.After(4 * time.Second)
	for {
		st, _ := m.status.Load().(string)
		if st == "SSH 握手超时，正在重试" {
			sawTimeout = true
		}
		if sawTimeout && st == "隧道已连接" {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("未按预期从握手超时恢复，sawTimeout=%t status=%q", sawTimeout, st)
		case <-time.After(10 * time.Millisecond):
		}
	}
	m.stop()
}

func TestScheduleRemoteReconnectDebounce(t *testing.T) {
	oldDelay := wakeReconnectDelay
	wakeReconnectDelay = 60 * time.Millisecond
	t.Cleanup(func() { wakeReconnectDelay = oldDelay })

	s := &ShellService{}
	s.remote.cfg = config.RemoteAccess{
		Enabled: true,
		Mode:    "ssh",
		Domain:  "dsh.example.com",
		SSH:     config.SSH{Host: "relay", RemotePort: 13080},
	}
	s.remote.port = 3080

	// 连续事件应被合并为同一个 timer，且 stop() 必须清理掉未触发的 timer。
	s.scheduleRemoteReconnect("system-wake")
	s.remote.mu.Lock()
	first := s.remote.wakeTimer
	s.remote.mu.Unlock()
	if first == nil {
		t.Fatal("未创建防抖定时器")
	}

	s.scheduleRemoteReconnect("ac-restored")
	s.remote.mu.Lock()
	second := s.remote.wakeTimer
	s.remote.stop()
	afterStop := s.remote.wakeTimer
	s.remote.mu.Unlock()
	if second == nil || second == first {
		t.Fatal("第二次事件未重置防抖定时器")
	}
	if afterStop != nil {
		t.Fatal("stop 未清理防抖定时器")
	}
}
