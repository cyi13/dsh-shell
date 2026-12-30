//go:build !windows

package dshproc

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// spawnDsh 以独立会话（Setsid）与持久化日志文件启动 dsh：
//  1. 不再依赖父进程持有的 PTY master，升级 DshShell 退出时不会向 dsh 发送 SIGHUP；
//  2. stdout/stderr 重定向到普通文件，旧壳退出关闭读端不会触发 SIGPIPE/EIO，
//     新壳可直接 Attach 接管同一个 dsh 进程。
func spawnDsh(cmd *exec.Cmd) (*dshChild, error) {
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

	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		reader.Close()
		_ = logFile.Close()
		_ = os.Remove(logPath)
		return nil, fmt.Errorf("start dsh: %w", err)
	}
	// 子进程已继承写入 fd，父进程立刻关闭自己的写入端句柄。
	_ = logFile.Close()

	return &dshChild{
		cmd:       cmd,
		out:       reader,
		logPath:   logPath,
		closeOut:  reader.Close,
		removeLog: func() { _ = os.Remove(logPath) },
	}, nil
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func killProcess(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
