//go:build windows

package shellupdater

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func cleanupOldArtifacts() {
	execPath, err := os.Executable()
	if err != nil {
		return
	}
	_ = os.Remove(execPath + ".old")
}

func applyAndScheduleRestart(exePath string) error {
	curExe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取当前可执行文件路径失败：%w", err)
	}
	parentDir := filepath.Dir(curExe)
	if err := checkWritableDir(parentDir); err != nil {
		return err
	}

	newExe := curExe + ".new"
	if err := copyFile(exePath, newExe); err != nil {
		return fmt.Errorf("复制新版可执行文件失败：%w", err)
	}

	backupExe := curExe + ".old"
	_ = os.Remove(backupExe)
	if err := os.Rename(curExe, backupExe); err != nil {
		_ = os.Remove(newExe)
		return fmt.Errorf("备份当前可执行文件失败：%w", err)
	}
	if err := os.Rename(newExe, curExe); err != nil {
		_ = os.Rename(backupExe, curExe)
		_ = os.Remove(newExe)
		return fmt.Errorf("替换可执行文件失败（已回滚）：%w", err)
	}

	// 启动脱离当前进程树的重启助手：通过环境变量传参避免路径含空格/中文时转义问题。
	ps := `$p=[int]$env:DSH_WAIT_PID; $e=$env:DSH_RESTART_EXE; for($i=0;$i -lt 150;$i++){ if(-not (Get-Process -Id $p -ErrorAction SilentlyContinue)){ break }; Start-Sleep -Milliseconds 200 }; Start-Process -FilePath $e`
	cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.Env = append(os.Environ(),
		"DSH_WAIT_PID="+strconv.Itoa(os.Getpid()),
		"DSH_RESTART_EXE="+curExe,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x00000008 | 0x00000200, // DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("应用已替换，但拉起重启助手失败（请手动重开 DshShell）：%w", err)
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}
