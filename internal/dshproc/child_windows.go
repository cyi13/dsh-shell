//go:build windows

package dshproc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// spawnDsh 在 Windows 上以独立进程组与日志文件启动 dsh：
// 1. npm 全局安装的 dsh 为 .cmd shim，需通过 cmd /C 启动；
// 2. stdout/stderr 写入独立日志文件（而非 pipe），旧壳热升级退出时不会因管道关闭中断 dsh。
func spawnDsh(cmd *exec.Cmd) (*dshChild, error) {
	if ext := strings.ToLower(filepath.Ext(cmd.Path)); ext == ".cmd" || ext == ".bat" {
		shim := cmd.Path
		inner := cmd.Args[1:]
		wrapped := exec.Command("cmd", append([]string{"/C", shim}, inner...)...)
		wrapped.Env = cmd.Env
		wrapped.Dir = cmd.Dir
		cmd = wrapped
	}

	logFile, logPath, err := createChildLogFile()
	if err != nil {
		return nil, fmt.Errorf("create dsh log file: %w", err)
	}
	reader, err := newFileTailReader(logPath)
	if err != nil {
		_ = logFile.Close()
		_ = os.Remove(logPath)
		return nil, fmt.Errorf("open dsh log reader: %w", err)
	}

	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}

	if err := cmd.Start(); err != nil {
		reader.Close()
		_ = logFile.Close()
		_ = os.Remove(logPath)
		return nil, err
	}
	_ = logFile.Close()

	return &dshChild{
		cmd:       cmd,
		out:       reader,
		logPath:   logPath,
		closeOut:  reader.Close,
		removeLog: func() { _ = os.Remove(logPath) },
	}, nil
}

const (
	winProcessQueryLimitedInfo = 0x1000
	winStillActive             = 259
)

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == winStillActive
}

func killProcess(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
