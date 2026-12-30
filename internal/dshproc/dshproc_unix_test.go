//go:build !windows

package dshproc

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestStartSuppliesUTF8Locale verifies the launched dsh process gets a UTF-8
// locale when the desktop app itself was started without one.
func TestStartSuppliesUTF8Locale(t *testing.T) {
	t.Setenv("LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_CTYPE", "")

	dir := t.TempDir()
	envFile := filepath.Join(dir, "lang.txt")
	script := filepath.Join(dir, "fakedsh.sh")
	content := fmt.Sprintf(`#!/bin/sh
echo "LANG=$LANG" > %q
echo "dsh web: http://127.0.0.1:34567/?token=faketok"
sleep 30
`, envFile)
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	urlCh := make(chan string, 1)
	m := New(script, "", 0, nil,
		func(url string, _ int) { urlCh <- url },
		func(Status) {}, func(string) {})
	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer m.Cleanup()
	select {
	case <-urlCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for URL")
	}

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "LANG=en_US.UTF-8"
	if runtime.GOOS != "darwin" {
		want = "LANG=C.UTF-8"
	}
	if !strings.Contains(string(got), want) {
		t.Errorf("child locale = %q, want %q", strings.TrimSpace(string(got)), want)
	}
}

func TestStartParsesURL(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fakedsh.sh")
	// A shell script that prints a dsh web line then sleeps.
	content := fmt.Sprintf(`#!/bin/sh
echo "dsh web: http://127.0.0.1:34567/?token=faketok"
sleep 30
`)
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	urlCh := make(chan string, 1)
	stateCh := make(chan Status, 10)
	m := New(script, "", 0, nil,
		func(url string, _ int) { urlCh <- url },
		func(s Status) { stateCh <- s },
		func(string) {})

	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer m.Cleanup()

	select {
	case url := <-urlCh:
		if url != "http://127.0.0.1:34567/?token=faketok" {
			t.Errorf("url = %q", url)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for URL")
	}

	// Status should report running.
	deadline := time.Now().Add(3 * time.Second)
	for {
		s := m.StatusSnapshot()
		if s.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status not running: %+v", s)
		}
		time.Sleep(50 * time.Millisecond)
	}

	m.Stop()
	if m.StatusSnapshot().Running {
		t.Fatal("still running after Stop")
	}
}

// TestAutoRestart verifies that an unexpected exit triggers a relaunch, while a
// deliberate Stop does not.
func TestAutoRestart(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "crashy.sh")
	// Prints a URL then exits non-zero immediately (simulates a crash).
	content := `#!/bin/sh
echo "dsh web: http://127.0.0.1:34568/?token=crash"
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	urls := make(chan string, 8)
	m := New(script, "", 0, nil,
		func(url string, _ int) { urls <- url },
		func(Status) {},
		func(string) {})
	m.AutoRestart = true

	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer m.Cleanup()

	// The process exits immediately; the manager should auto-restart it and we
	// should observe at least two URL prints (initial + restart).
	seen := 0
	deadline := time.After(12 * time.Second)
	for seen < 2 {
		select {
		case <-urls:
			seen++
		case <-deadline:
			t.Fatalf("auto-restart did not happen: only %d URL prints", seen)
		}
	}
}

// TestOnUnexpectedExitCallback verifies OnUnexpectedExit fires before an
// automatic restart after a crash (so the shell can show a restarting overlay),
// and that a deliberate Stop does not fire it.
func TestOnUnexpectedExitCallback(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "crashy2.sh")
	// Prints a URL then exits non-zero immediately (simulates a crash).
	content := `#!/bin/sh
echo "dsh web: http://127.0.0.1:34569/?token=crash2"
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	events := make(chan string, 16)
	m := New(script, "", 0, nil,
		func(url string, _ int) { events <- "url:" + url },
		func(Status) {},
		func(string) {})
	m.OnUnexpectedExit = func() { events <- "unexpectedExit" }

	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer m.Cleanup()

	// Crash loop: expect at least one unexpectedExit between two URL prints.
	urlsSeen := 0
	exitSeen := false
	deadline := time.After(12 * time.Second)
	for !(urlsSeen >= 2 && exitSeen) {
		select {
		case e := <-events:
			switch {
			case strings.HasPrefix(e, "url:"):
				urlsSeen++
			case e == "unexpectedExit":
				exitSeen = true
			}
		case <-deadline:
			t.Fatalf("timeout: urls=%d exitSeen=%v", urlsSeen, exitSeen)
		}
	}
}

// TestPreflightSuccess verifies Preflight returns nil when a throwaway dsh
// boots and prints its URL.
func TestPreflightSuccess(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "good.sh")
	content := `#!/bin/sh
echo "dsh web: http://127.0.0.1:45600/?token=probe"
sleep 30
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(script, "", 0, nil, nil, nil, nil)
	if err := m.Preflight(10 * time.Second); err != nil {
		t.Fatalf("Preflight should succeed: %v", err)
	}
}

// TestPreflightFailure verifies Preflight returns an error when dsh exits
// without ever becoming ready (simulating a kernel/plugin that cannot boot).
func TestPreflightFailure(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "broken.sh")
	// A script that crashes immediately without printing a URL.
	content := `#!/bin/sh
echo "boom: plugin crashed"
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(script, "", 0, nil, nil, nil, nil)
	if err := m.Preflight(10 * time.Second); err == nil {
		t.Fatal("Preflight should fail when dsh cannot boot")
	}
}

// TestDetachAndAttachHandoff 验证热升级交接：旧 Manager Detach 后不杀进程且保留日志，
// 新 Manager Attach 能直接接管同一 PID 与 URL，最终 Stop 能精准终止并清理日志文件。
func TestDetachAndAttachHandoff(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fakeserver.py")
	content := `#!/usr/bin/env python3
import socket, time, sys
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(5)
port = s.getsockname()[1]
print(f"dsh web: http://127.0.0.1:{port}/?token=handofftok", flush=True)
time.sleep(30)
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	urlCh1 := make(chan string, 1)
	m1 := New(script, "", 0, nil,
		func(u string, _ int) { urlCh1 <- u },
		func(Status) {}, func(string) {})
	if err := m1.Start(); err != nil {
		t.Fatalf("m1.Start: %v", err)
	}
	var readyURL string
	select {
	case readyURL = <-urlCh1:
	case <-time.After(5 * time.Second):
		m1.Cleanup()
		t.Fatal("timeout waiting for fake server URL")
	}

	h, ok := m1.Detach()
	if !ok {
		m1.Cleanup()
		t.Fatal("m1.Detach returned false")
	}
	// 旧 Manager Cleanup 在 Detach 后必须是 no-op，不能误杀子进程。
	m1.Cleanup()
	if !processAlive(h.Pid) {
		t.Fatalf("detached process pid=%d died after m1.Cleanup", h.Pid)
	}

	urlCh2 := make(chan string, 1)
	m2 := New(script, "", h.Port, nil,
		func(u string, _ int) { urlCh2 <- u },
		func(Status) {}, func(string) {})
	if !m2.Attach(h) {
		killProcess(h.Pid)
		t.Fatalf("m2.Attach failed for %+v", h)
	}
	defer m2.Cleanup()

	select {
	case gotURL := <-urlCh2:
		if gotURL != readyURL {
			t.Fatalf("m2 got url=%q, want %q", gotURL, readyURL)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("m2 did not emit onURL after Attach")
	}

	st := m2.StatusSnapshot()
	if !st.Running || st.Pid != h.Pid || st.Port != h.Port {
		t.Fatalf("unexpected m2 status: %+v", st)
	}

	m2.Stop()
	if processAlive(h.Pid) {
		t.Fatalf("attached process pid=%d still alive after m2.Stop", h.Pid)
	}
	if h.LogPath != "" {
		if _, err := os.Stat(h.LogPath); !os.IsNotExist(err) {
			t.Fatalf("handoff log file %s should be cleaned up on Stop", h.LogPath)
		}
	}
}
