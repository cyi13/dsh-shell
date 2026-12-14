package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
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

type remoteManager struct {
	mu     sync.Mutex
	cfg    config.RemoteAccess
	port   int
	cancel context.CancelFunc
	done   chan struct{}
	closed bool
	status atomic.Value
}

func (m *remoteManager) stop() {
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

func tunnelArgs(c config.SSH, p int) []string {
	return []string{
		"-NT", "-S", "none", "-o", "ForkAfterAuthentication=no",
		"-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=3",
		"-o", "PermitLocalCommand=yes", "-o", "LocalCommand=echo DSH_READY",
		"-R", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", c.RemotePort, p), c.Host}
}

func (m *remoteManager) run(ctx context.Context, c config.SSH, p int, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, "ssh", tunnelArgs(c, p)...)
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			m.status.Store("SSH 启动失败，请检查安装后重新连接")
			return
		}
		scan := bufio.NewScanner(out)
		for scan.Scan() {
			if scan.Text() == "DSH_READY" {
				m.status.Store("隧道已连接")
			}
		}
		_ = cmd.Wait()
		if ctx.Err() != nil {
			return
		}
		m.status.Store("SSH 断开，检查认证和端口，正在重试")
		// 与原 launchd 的默认重启间隔一致，避免连续失败时空转。
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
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
