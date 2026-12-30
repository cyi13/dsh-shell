package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cyi13/dsh-shell/internal/config"
)

var (
	tunnelReadyTimeout = 25 * time.Second
	tunnelRetryDelay   = 10 * time.Second
	wakeReconnectDelay = 3 * time.Second
)

type remoteManager struct {
	keepAwakeOnAC bool
	mu            sync.Mutex
	cfg           config.RemoteAccess
	port          int
	cancel        context.CancelFunc
	done          chan struct{}
	wakeTimer     *time.Timer
	closed        bool
	status        atomic.Value
}

func (m *remoteManager) stop() {
	if m.wakeTimer != nil {
		m.wakeTimer.Stop()
		m.wakeTimer = nil
	}
	if m.cancel != nil {
		m.cancel()
		<-m.done
		m.cancel = nil
	}
	m.port = 0
}

func (s *ShellService) syncRemote(force bool) {
	m := &s.remote
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || s.proc == nil {
		return
	}
	st := s.proc.StatusSnapshot()
	p := st.Port
	if !st.Running || st.URL == "" {
		p = 0
	}
	valid := m.cfg.Enabled && p != 0 && m.cfg.Validate() == nil
	setKeepAwake(m.keepAwakeOnAC && valid)
	setWakeMonitor(valid && m.cfg.Mode == "ssh")
	if !force && p == m.port {
		return
	}
	m.stop()
	m.port = p
	r := m.cfg
	switch {
	case !r.Enabled:
		m.status.Store("已关闭")
	case r.Validate() != nil:
		m.status.Store("配置错误")
	case p == 0:
		m.status.Store("等待本地服务")
	case r.Mode == "proxy":
		m.status.Store("外部管理")
	default:
		ctx, cancel := context.WithCancel(context.Background())
		m.cancel = cancel
		m.done = make(chan struct{})
		m.status.Store("连接中")
		go m.run(ctx, r.SSH, p, m.done)
	}
}

func (s *ShellService) scheduleRemoteReconnect(reason string) {
	m := &s.remote
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || !m.cfg.Enabled || m.cfg.Mode != "ssh" || m.port == 0 || m.cfg.Validate() != nil {
		return
	}
	if m.wakeTimer != nil {
		m.wakeTimer.Stop()
	}
	log.Printf("[remote] 收到 %s 事件，%s 后重建 SSH 隧道", reason, wakeReconnectDelay)
	m.wakeTimer = time.AfterFunc(wakeReconnectDelay, func() {
		log.Printf("[remote] 开始执行 %s 触发的 SSH 隧道重建", reason)
		s.syncRemote(true)
	})
}

func tunnelArgs(c config.SSH, p int) []string {
	return []string{
		"-NT", "-S", "none", "-o", "ForkAfterAuthentication=no",
		"-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes",
		"-o", "ConnectTimeout=10", "-o", "ConnectionAttempts=1",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"-o", "PermitLocalCommand=yes", "-o", "LocalCommand=echo DSH_READY",
		"-R", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", c.RemotePort, p), c.Host}
}

// 只保留错误分类，不把 SSH 输出中的主机、用户和密钥路径带到界面。
type tunnelDiagnostic struct {
	line   bytes.Buffer
	reason string
}

func (d *tunnelDiagnostic) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		part, rest, complete := bytes.Cut(p, []byte{'\n'})
		d.line.Write(part)
		if complete {
			d.classify()
		}
		p = rest
	}
	return n, nil
}

func (d *tunnelDiagnostic) classify() {
	line := strings.ToLower(d.line.String())
	d.line.Reset()
	switch {
	case strings.Contains(line, "remote port forwarding failed"):
		d.reason = "远程端口绑定失败，请检查占用或转发权限"
	case strings.Contains(line, "permission denied"):
		d.reason = "SSH 身份认证失败，请检查密钥"
	case strings.Contains(line, "timed out"), strings.Contains(line, "timeout"):
		d.reason = "SSH 连接超时"
	case strings.Contains(line, "no route to host"), strings.Contains(line, "network is unreachable"), strings.Contains(line, "could not resolve hostname"), strings.Contains(line, "connection refused"):
		d.reason = "SSH 服务器不可达"
	}
}

func (d *tunnelDiagnostic) status() string {
	d.classify()
	if d.reason == "" {
		return "SSH 断开，检查认证和端口，正在重试"
	}
	return d.reason + "，正在重试"
}

func (m *remoteManager) run(ctx context.Context, c config.SSH, p int, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		attemptCtx, attemptCancel := context.WithCancel(ctx)
		cmd := exec.CommandContext(attemptCtx, "ssh", tunnelArgs(c, p)...)
		var diagnostic tunnelDiagnostic
		cmd.Stderr = &diagnostic
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			attemptCancel()
			log.Printf("[remote] SSH 进程启动失败: %v", err)
			m.status.Store("SSH 启动失败，请检查安装后重新连接")
			return
		}
		var ready atomic.Bool
		var timedOut atomic.Bool
		// TUN/代理模式下 TCP connect 可能立即成功但握手卡死，此时 ServerAlive 尚未生效，
		// 必须由宿主兜底限制握手就绪超时，避免单个 ssh 子进程永久挂死。
		readyTimer := time.AfterFunc(tunnelReadyTimeout, func() {
			if !ready.Load() {
				timedOut.Store(true)
				attemptCancel()
			}
		})
		scan := bufio.NewScanner(out)
		for scan.Scan() {
			if scan.Text() == "DSH_READY" && ready.CompareAndSwap(false, true) {
				readyTimer.Stop()
				m.status.Store("隧道已连接")
				log.Printf("[remote] SSH 隧道已连接 (remotePort=%d localPort=%d)", c.RemotePort, p)
			}
		}
		_ = cmd.Wait()
		readyTimer.Stop()
		attemptCancel()
		if ctx.Err() != nil {
			return
		}
		status := diagnostic.status()
		if timedOut.Load() {
			status = "SSH 握手超时，正在重试"
		}
		m.status.Store(status)
		log.Printf("[remote] SSH 隧道退出 (ready=%t timedOut=%t): %s", ready.Load(), timedOut.Load(), status)
		// 与原 launchd 的默认重启间隔一致，避免连续失败时空转。
		select {
		case <-ctx.Done():
			return
		case <-time.After(tunnelRetryDelay):
		}
	}
}

func (s *ShellService) ReconnectRemote() { s.syncRemote(true) }

func (s *ShellService) SSHHosts() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(home, ".ssh", "config"))
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, errors.New("无法读取 SSH 配置")
	}
	defer f.Close()
	var hosts []string
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		line, _, _ := strings.Cut(scan.Text(), "#")
		fields := strings.Fields(strings.Replace(line, "=", " ", 1))
		if len(fields) > 1 && strings.EqualFold(fields[0], "Host") {
			for _, h := range fields[1:] {
				if !strings.ContainsAny(h, "*!?") {
					hosts = append(hosts, h)
				}
			}
		}
	}
	return hosts, scan.Err()
}

func (s *ShellService) TestRemote() (string, error) {
	m := &s.remote
	m.mu.Lock()
	r, p := m.cfg, m.port
	m.mu.Unlock()
	if !r.Enabled || r.Validate() != nil || p == 0 {
		return "", errors.New("请先启用远程访问并等待本地服务就绪")
	}
	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var local []byte
	for _, addr := range []string{fmt.Sprintf("http://127.0.0.1:%d/", p), "https://" + r.Domain + "/"} {
		req, _ := http.NewRequest("GET", addr, nil)
		req.Host = r.Domain
		resp, err := client.Do(req)
		if err != nil {
			if local == nil {
				return "", errors.New("本地 DSH 服务无法连接")
			}
			return "", remoteNetworkError(err)
		}
		if local != nil {
			if msg, failure := entryResult(resp); msg != "" || failure != nil {
				resp.Body.Close()
				return msg, failure
			}
		}
		var reader io.Reader = resp.Body
		if local != nil {
			reader = io.LimitReader(reader, int64(len(local))+1)
		}
		body, err := io.ReadAll(reader)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 401 || !bytes.Contains(body, []byte("dsh-device-pairing")) {
			return "", fmt.Errorf("%s 未返回预期的 DSH 登录页（HTTP %d）", addr, resp.StatusCode)
		}
		if local != nil && !bytes.Equal(local, body) {
			return "", errors.New("公网与本地登录页面不一致")
		}
		local = body
	}
	return "HTTPS 证书有效，公网与本地均返回相同的 DSH 登录页", nil
}

func remoteNetworkError(err error) error {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	switch {
	case errors.As(err, &dns):
		return errors.New("远程域名 DNS 解析失败")
	case errors.As(err, &cert):
		return errors.New("远程 TLS 证书验证失败")
	case errors.As(err, &record):
		return errors.New("远程 TLS 握手失败，请检查 HTTPS 配置")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("远程 HTTPS 请求超时")
	default:
		return errors.New("无法连接远程 HTTPS 入口")
	}
}

// 入口的认证挑战或重定向只能证明入口可达，不能证明后端可用。
func entryResult(resp *http.Response) (string, error) {
	const prefix = "本地 DSH 正常，HTTPS 入口可达；"
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		if resp.Header.Get("WWW-Authenticate") != "" {
			return prefix + "需要额外身份认证，尚未验证代理后的 DSH。", nil
		}
	case 301, 302, 303, 307, 308:
		if resp.Header.Get("Location") != "" {
			return prefix + "收到重定向，未跟随，尚未验证代理后的 DSH。", nil
		}
	case http.StatusForbidden:
		return "", errors.New("远程访问被拒绝（HTTP 403）")
	case 502, 503, 504:
		return "", fmt.Errorf("远程代理或后端服务异常（HTTP %d），请检查隧道和上游服务", resp.StatusCode)
	}
	return "", nil
}
