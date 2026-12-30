// Package dshproc manages the `dsh --profile web` child process: spawning it,
// watching stdout for the printed URL, reporting lifecycle, and restarting on
// crash. It is the desktop shell's bridge to the dsh web server.
package dshproc

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// HandoffState 描述热升级 DshShell 时交接给新进程接管的运行中 dsh 实例。
type HandoffState struct {
	Pid       int       `json:"pid"`
	Port      int       `json:"port"`
	URL       string    `json:"url"`
	Bin       string    `json:"bin,omitempty"`
	Home      string    `json:"home,omitempty"`
	LogPath   string    `json:"logPath,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Status describes the current dsh child lifecycle.
type Status struct {
	Running  bool   `json:"running"`
	Pid      int    `json:"pid"`
	URL      string `json:"url"` // full authenticated URL (may be bare when local-no-auth)
	Port     int    `json:"port"`
	Home     string `json:"home"`
	Bin      string `json:"bin"`
	ExitCode int    `json:"exitCode"`
	Err      string `json:"err,omitempty"`
}

// URLRe matches the line `dsh web: http://127.0.0.1:PORT` with optional
// `?token=...` (token absent when local-no-auth is configured).
var URLRe = regexp.MustCompile(`https?://(127\.0\.0\.1|localhost|\[::1\]):(\d+)(?:/\?token=\S+)?`)

// LogFunc receives child stdout/stderr lines (and other diagnostics).
type LogFunc func(line string)

// Manager owns the dsh child process.
type Manager struct {
	mu          sync.Mutex
	bin         string
	home        string
	port        int
	extra       []string
	cmd         *exec.Cmd
	child       *dshChild // running child: detached session + tailed log file
	attachedPid int       // non-zero when attached to a handed-off dsh process
	logPath     string
	url         string
	running     bool
	exit        int
	errMsg      string
	stopping    bool // true when Stop/Cleanup/Detach was requested by the user/app

	// AutoRestart re-launches dsh if it exits unexpectedly (crash/kill).
	AutoRestart bool

	// OnUnexpectedExit, when set, is invoked (on a fresh goroutine, outside the
	// manager lock) right before an automatic restart of a dsh that exited on
	// its own (crash/kill). It lets the shell drop a "restarting…" overlay into
	// the live dsh page so the user never stares at a dead connection.
	OnUnexpectedExit func()

	onURL   func(url string, port int) // called once the URL is parsed
	onState func(status Status)        // called on any lifecycle change
	log     LogFunc

	// context cancelled to stop the stdout scanner
	cancel    context.CancelFunc
	watchStop chan struct{}
	done      chan struct{}
}

// New creates a Manager. bin/home/port/extra come from config; onURL is
// invoked when the dsh URL is available; onState on lifecycle changes.
func New(bin, home string, port int, extra []string, onURL func(string, int), onState func(Status), log LogFunc) *Manager {
	return &Manager{
		bin:         bin,
		home:        home,
		AutoRestart: true,
		port:        port,
		extra:       extra,
		onURL:       onURL,
		onState:     onState,
		log:         log,
		done:        make(chan struct{}),
	}
}

// StatusSnapshot returns the current status without locking side effects.
func (m *Manager) StatusSnapshot() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

func (m *Manager) snapshotLocked() Status {
	s := Status{
		Running:  m.running,
		Pid:      0,
		URL:      m.url,
		Port:     m.port,
		Home:     m.home,
		Bin:      m.bin,
		ExitCode: m.exit,
		Err:      m.errMsg,
	}
	if m.cmd != nil && m.cmd.Process != nil {
		s.Pid = m.cmd.Process.Pid
	} else if m.attachedPid > 0 {
		s.Pid = m.attachedPid
	}
	return s
}

// notifyLocked captures a snapshot and fires the state callback WITHOUT
// holding m.mu, so the callback may re-enter the manager (e.g. StatusSnapshot
// from a tray menu rebuild) without deadlocking.
func (m *Manager) notifyLocked() {
	if m.onState != nil {
		// Snapshot is already valid under the caller's lock; copy the
		// callback ref so we can drop the lock before invoking.
		snap := m.snapshotLocked()
		cb := m.onState
		// The caller holds m.mu; we must not invoke while holding it. This
		// function is only ever called while the lock is held, so schedule the
		// callback after unlock via a fresh goroutine.
		go cb(snap)
	}
}

func (m *Manager) logf(format string, args ...any) {
	if m.log != nil {
		m.log(fmt.Sprintf(format, args...))
	}
}

// replaceEnv returns env with the PWD entry replaced by value (or appended if
// absent), preserving other entries.
func replaceEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := env[:0]
	found := false
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			out = append(out, prefix+value)
			found = true
		} else {
			out = append(out, e)
		}
	}
	if !found {
		out = append(out, prefix+value)
	}
	return out
}

// withUTF8Locale adds a UTF-8 locale when the launching environment has none.
// Finder/launchd starts the app without LANG or LC_*, and the PTY shells inherit
// that: zsh in the C locale counts a multibyte prompt glyph by its bytes, so
// its cursor calculations drift from the input line (zsh-autosuggestions then
// draws the grey suggestion under the wrong cell). Keep a caller-set locale.
func withUTF8Locale(env []string) []string {
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		prefix := key + "="
		for _, entry := range env {
			if strings.HasPrefix(entry, prefix) && entry != prefix {
				return env
			}
		}
	}
	switch runtime.GOOS {
	case "windows":
		return env
	case "darwin":
		return replaceEnv(env, "LANG", "en_US.UTF-8")
	default:
		return replaceEnv(env, "LANG", "C.UTF-8")
	}
}

// resolveBin returns the dsh executable path.
func (m *Manager) resolveBin() (string, error) {
	if m.bin != "" {
		if _, err := os.Stat(m.bin); err == nil {
			return m.bin, nil
		}
		return "", fmt.Errorf("configured dsh binary not found: %s", m.bin)
	}
	bin, err := exec.LookPath("dsh")
	if err != nil {
		return "", fmt.Errorf("dsh not found on PATH: %w", err)
	}
	return bin, nil
}

// Start launches dsh. It is safe to call again to restart.
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		return nil
	}

	bin, err := m.resolveBin()
	if err != nil {
		m.errMsg = err.Error()
		m.notifyLocked()
		return err
	}
	m.bin = bin

	args := []string{"--profile", "web", "--no-open"}
	if m.port > 0 {
		args = append(args, "--port", fmt.Sprintf("%d", m.port))
	}
	args = append(args, m.extra...)

	cmd := exec.Command(bin, args...)
	cmd.Env = os.Environ()
	cmd.Env = withUTF8Locale(cmd.Env)
	if m.home != "" {
		cmd.Env = append(cmd.Env, "DSH_HOME="+m.home)
	}
	// GUI-launched processes can inherit a corrupted PWD (non-ASCII paths get
	// mangled by LaunchServices), which dsh may read as its workspace root and
	// then hang opening files. Give dsh a clean, real working directory and a
	// consistent PWD so it never sees the mangled one.
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
		cmd.Env = replaceEnv(cmd.Env, "PWD", home)
	}

	// Spawn the child and get its output stream. On Unix this is a pty (dsh
	// hangs without a controlling terminal when GUI-launched); on Windows it is
	// a merged stdout/stderr pipe.
	child, err := spawnDsh(cmd)
	if err != nil {
		m.errMsg = err.Error()
		m.notifyLocked()
		return err
	}
	m.child = child
	cmd = child.cmd // on Windows spawnDsh may wrap a .cmd shim; the real process is child.cmd
	m.cmd = cmd
	m.attachedPid = 0
	m.logPath = child.logPath
	stdout := child.out

	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.done = make(chan struct{})
	m.running = true
	m.stopping = false
	m.exit = 0
	m.errMsg = ""
	m.url = ""
	m.logf("dsh spawned pid=%d args=%v", cmd.Process.Pid, args)

	go m.scan(ctx, stdout)
	go m.wait(cmd, child, m.done)
	m.notifyLocked()
	return nil
}

// scan reads the pty/stdout, looking for the dsh web URL.
func (m *Manager) scan(ctx context.Context, stdout io.Reader) {
	m.logf("scan: started")
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		// Under a pty, lines end with \r\n; strip the \r so the URL matcher
		// and log lines stay clean.
		line := strings.TrimRight(sc.Text(), "\r")
		m.logf("dsh> %s", line)
		if mm := URLRe.FindStringSubmatch(line); mm != nil {
			u := mm[0]
			port := 0
			fmt.Sscanf(mm[2], "%d", &port)
			// Normalise: a bare http://host:port (local-no-auth mode prints the
			// URL without a path) should navigate to "/", not the bare origin.
			if parsed, err := url.Parse(u); err == nil && parsed.Path == "" && parsed.RawQuery == "" {
				parsed.Path = "/"
				u = parsed.String()
			}
			m.mu.Lock()
			m.url = u
			if port > 0 {
				m.port = port
			}
			onURL := m.onURL
			m.notifyLocked()
			m.mu.Unlock()
			m.logf("dsh ready: %s", u)
			if onURL != nil {
				onURL(u, port)
			}
		}
	}
	m.mu.Lock()
	m.notifyLocked()
	m.mu.Unlock()
}

// wait reaps the process and reports exit.
func (m *Manager) wait(cmd *exec.Cmd, child *dshChild, done chan struct{}) {
	err := cmd.Wait()
	m.mu.Lock()
	restart := false
	if m.cmd == cmd {
		m.running = false
		if cmd.ProcessState != nil {
			m.exit = cmd.ProcessState.ExitCode()
		}
		if err != nil {
			m.errMsg = err.Error()
		}
		m.cmd = nil
		m.cancel = nil
		m.logPath = ""
		// Close the child's output stream (draining remaining log lines) and
		// remove the temporary log file once the process has exited.
		if child != nil {
			child.closeOut()
			child.removeLog()
		}
		m.child = nil
		// Auto-restart on unexpected exit (not a user Stop, not app shutdown).
		if m.AutoRestart && !m.stopping {
			restart = true
			m.logf("dsh exited unexpectedly (code=%d), scheduling restart", m.exit)
		}
		m.notifyLocked()
	}
	m.mu.Unlock()
	close(done)

	if restart {
		m.handleUnexpectedExit()
	}
}

func (m *Manager) handleUnexpectedExit() {
	// Let the owner show a "restarting…" overlay before the gap, so a live
	// dsh page never stares at a dead connection. Run on a fresh goroutine
	// (we are not on the main thread here) and never under m.mu.
	if m.OnUnexpectedExit != nil {
		go m.OnUnexpectedExit()
	}
	// Back off briefly to avoid a tight crash-restart loop, then relaunch.
	time.Sleep(2 * time.Second)
	m.mu.Lock()
	stillStopping := m.stopping
	m.mu.Unlock()
	if !stillStopping {
		if err := m.Start(); err != nil {
			m.logf("auto-restart dsh failed: %v", err)
		}
	}
}

// Detach 在 DshShell 热升级退出前放弃对当前 dsh 的停止权，保留运行中的进程与日志文件，
// 返回可供新壳 Attach 接管的交接信息。
func (m *Manager) Detach() (HandoffState, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running || m.url == "" || m.port <= 0 {
		return HandoffState{}, false
	}
	pid := m.attachedPid
	if m.cmd != nil && m.cmd.Process != nil {
		pid = m.cmd.Process.Pid
	}
	if pid <= 0 {
		return HandoffState{}, false
	}
	state := HandoffState{
		Pid:       pid,
		Port:      m.port,
		URL:       m.url,
		Bin:       m.bin,
		Home:      m.home,
		LogPath:   m.logPath,
		CreatedAt: time.Now(),
	}
	m.stopping = true
	m.running = false
	m.cmd = nil
	m.attachedPid = 0
	if m.child != nil {
		// 仅停止本进程 tail 读取，保留日志文件供运行中的 dsh 继续写入。
		m.child.closeOut()
		m.child = nil
	}
	if m.watchStop != nil {
		close(m.watchStop)
		m.watchStop = nil
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.logf("dsh detached for hot handoff pid=%d port=%d", pid, state.Port)
	return state, true
}

// Attach 接管由旧 DshShell 交接过来的运行中 dsh 进程。
// 会双重校验 PID 存活与本地端口连通性，校验不通过时返回 false，调用方应回退到正常 Start。
func (m *Manager) Attach(h HandoffState) bool {
	if h.Pid <= 0 || h.Port <= 0 || h.URL == "" {
		return false
	}
	age := time.Since(h.CreatedAt)
	if age < -time.Minute || age > 2*time.Minute {
		return false
	}
	if !processAlive(h.Pid) {
		return false
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", h.Port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()

	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return false
	}
	m.running = true
	m.stopping = false
	m.cmd = nil
	m.child = nil
	m.attachedPid = h.Pid
	m.port = h.Port
	m.url = h.URL
	if h.Bin != "" {
		m.bin = h.Bin
	}
	if h.Home != "" {
		m.home = h.Home
	}
	m.logPath = h.LogPath
	m.exit = 0
	m.errMsg = ""
	watchStop := make(chan struct{})
	done := make(chan struct{})
	m.watchStop = watchStop
	m.done = done
	onURL := m.onURL
	m.notifyLocked()
	m.mu.Unlock()

	m.logf("dsh attached from hot handoff pid=%d port=%d", h.Pid, h.Port)
	go m.watchAttached(h.Pid, h.LogPath, watchStop, done)
	if onURL != nil {
		onURL(h.URL, h.Port)
	}
	return true
}

func (m *Manager) watchAttached(pid int, logPath string, stop <-chan struct{}, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if processAlive(pid) {
				continue
			}
			m.mu.Lock()
			restart := false
			if m.attachedPid == pid {
				m.running = false
				m.attachedPid = 0
				m.watchStop = nil
				m.logPath = ""
				if logPath != "" {
					_ = os.Remove(logPath)
				}
				if m.AutoRestart && !m.stopping {
					restart = true
					m.logf("attached dsh pid=%d exited unexpectedly, scheduling restart", pid)
				}
				m.notifyLocked()
			}
			m.mu.Unlock()
			if restart {
				m.handleUnexpectedExit()
			}
			return
		}
	}
}

// Stop terminates the child (spawned or attached) and waits for it to exit.
func (m *Manager) Stop() {
	m.mu.Lock()
	m.stopping = true
	cmd := m.cmd
	attachedPid := m.attachedPid
	logPath := m.logPath
	watchStop := m.watchStop
	done := m.done
	if (cmd == nil || cmd.Process == nil) && attachedPid <= 0 {
		m.mu.Unlock()
		return
	}
	if attachedPid > 0 {
		m.running = false
		m.attachedPid = 0
		m.watchStop = nil
		m.logPath = ""
		if watchStop != nil {
			close(watchStop)
		}
		m.notifyLocked()
	}
	m.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		m.logf("stopping dsh pid=%d", cmd.Process.Pid)
		_ = cmd.Process.Kill()
		if done != nil {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				m.logf("dsh did not exit in time")
			}
		}
		return
	}

	m.logf("stopping attached dsh pid=%d", attachedPid)
	killProcess(attachedPid)
	if logPath != "" {
		_ = os.Remove(logPath)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

// Restart stops and starts dsh again, preserving config.
func (m *Manager) Restart() error {
	m.mu.Lock()
	m.stopping = false // restart is intentional; the new process should auto-restart
	m.mu.Unlock()
	m.Stop()
	return m.Start()
}

// Preflight verifies that dsh can actually boot with the current configuration
// (binary / DSH_HOME / profile plugins) before committing to a restart or an
// update. It launches a throwaway dsh web instance on an OS-assigned port
// (--port 0, so it never collides with the live instance), waits for it to
// print its ready URL, and kills it. Returns nil when boot succeeded; a
// descriptive error when the process exits early, hangs, or never becomes
// ready — which is exactly what happens when an installed kernel is
// incompatible with the current profile plugins, or a plugin was edited into a
// broken state.
//
// It intentionally does not touch the running instance's state (m.cmd etc.).
func (m *Manager) Preflight(timeout time.Duration) error {
	m.mu.Lock()
	bin := m.bin
	home := m.home
	extra := append([]string(nil), m.extra...)
	m.mu.Unlock()

	if bin == "" {
		var err error
		bin, err = m.resolveBin()
		if err != nil {
			return fmt.Errorf("preflight: %w", err)
		}
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}

	// Probe on an OS-assigned port so it can never collide with the live dsh.
	args := []string{"--profile", "web", "--no-open", "--port", "0"}
	args = append(args, extra...)

	cmd := exec.Command(bin, args...)
	cmd.Env = os.Environ()
	cmd.Env = withUTF8Locale(cmd.Env)
	if home != "" {
		cmd.Env = append(cmd.Env, "DSH_HOME="+home)
	}
	if h, err := os.UserHomeDir(); err == nil {
		cmd.Dir = h
		cmd.Env = replaceEnv(cmd.Env, "PWD", h)
	}

	child, err := spawnDsh(cmd)
	if err != nil {
		return fmt.Errorf("preflight start: %w", err)
	}
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		if child.cmd != nil {
			_ = child.cmd.Wait()
		}
		// 进程退出后通知 fileTailReader 排空残余输出并返回 EOF。
		child.closeOut()
	}()
	defer func() {
		if child.cmd != nil && child.cmd.Process != nil {
			_ = child.cmd.Process.Kill()
		}
		<-waitDone
		child.closeOut()
		child.removeLog()
	}()

	ready := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(child.out)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			if URLRe.MatchString(line) {
				ready <- nil
				return
			}
		}
		ready <- fmt.Errorf("process exited before printing a ready URL")
	}()

	select {
	case <-time.After(timeout):
		if child.cmd != nil && child.cmd.Process != nil {
			_ = child.cmd.Process.Kill()
		}
		return fmt.Errorf("preflight: dsh did not become ready within %s", timeout)
	case err := <-ready:
		if err != nil {
			return fmt.Errorf("preflight: %w", err)
		}
	}
	return nil
}

// SetConfig updates the launch configuration (binary/home/port/extra). It takes
// effect on the next Start/Restart; callers typically SetConfig then Restart.
func (m *Manager) SetConfig(bin, home string, port int, extra []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bin = bin
	m.home = home
	m.port = port
	m.extra = append([]string(nil), extra...)
}

// Cleanup stops the child; safe to call from OnShutdown.
func (m *Manager) Cleanup() {
	m.Stop()
}
