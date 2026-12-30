//go:build darwin

package shellupdater

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func findAppBundle(execPath string) (string, error) {
	resolved, err := filepath.EvalSymlinks(execPath)
	if err == nil && resolved != "" {
		execPath = resolved
	}
	dir := filepath.Clean(execPath)
	for {
		if strings.HasSuffix(dir, ".app") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("当前不是从 .app 应用包运行（%s），无法自动替换，请从发布页手动更新", execPath)
		}
		dir = parent
	}
}

func cleanupOldArtifacts() {
	execPath, err := os.Executable()
	if err != nil {
		return
	}
	curApp, err := findAppBundle(execPath)
	if err != nil {
		return
	}
	_ = os.RemoveAll(curApp + ".old")
}

func applyAndScheduleRestart(zipPath string) error {
	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取当前应用路径失败：%w", err)
	}
	curApp, err := findAppBundle(execPath)
	if err != nil {
		return err
	}
	parentDir := filepath.Dir(curApp)
	if err := checkWritableDir(parentDir); err != nil {
		return err
	}

	stageDir, err := os.MkdirTemp(parentDir, ".dshshell-update-*")
	if err != nil {
		return fmt.Errorf("创建临时解压目录失败：%w", err)
	}
	defer os.RemoveAll(stageDir)

	if out, err := exec.Command("ditto", "-x", "-k", zipPath, stageDir).CombinedOutput(); err != nil {
		return fmt.Errorf("解压桌面端更新包失败：%v %s", err, strings.TrimSpace(string(out)))
	}

	newApp := filepath.Join(stageDir, "DshShell.app")
	if _, err := os.Stat(filepath.Join(newApp, "Contents", "MacOS", "DshShell")); err != nil {
		return fmt.Errorf("更新包结构无效，缺少主可执行文件：%w", err)
	}
	// 清除可能携带的隔离属性，避免 ad-hoc 签名重启后被 Gatekeeper 拦截。
	_ = exec.Command("xattr", "-dr", "com.apple.quarantine", newApp).Run()
	if out, err := exec.Command("codesign", "--verify", "--strict", newApp).CombinedOutput(); err != nil {
		return fmt.Errorf("新版应用包签名校验失败：%v %s", err, strings.TrimSpace(string(out)))
	}

	backupApp := curApp + ".old"
	_ = os.RemoveAll(backupApp)
	if err := os.Rename(curApp, backupApp); err != nil {
		return fmt.Errorf("备份当前应用失败：%w", err)
	}
	if err := os.Rename(newApp, curApp); err != nil {
		// 替换失败时立即回滚旧应用包。
		_ = os.Rename(backupApp, curApp)
		return fmt.Errorf("替换应用包失败（已回滚）：%w", err)
	}

	// 启动脱离当前进程组的重启助手：等待当前进程优雅退出（含停止 dsh 与隧道）后再打开新版。
	script := `pid="$1"; app="$2"; i=0; while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.2; i=$((i+1)); done; open -n "$app"`
	cmd := exec.Command("/bin/sh", "-c", script, "_", strconv.Itoa(os.Getpid()), curApp)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("应用已替换，但拉起重启助手失败（请手动重开 DshShell）：%w", err)
	}
	return nil
}
