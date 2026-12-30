// Package shellupdater 管理 DshShell 桌面壳自身基于 GitHub Releases 的更新：
// 通过 GitHub 网页 releases/latest 重定向检查最新正式版（避免 api.github.com 匿名 60 次/小时限流），
// 下载对应平台产物并校验 SHA256，最后由用户确认后原地替换并重启。
package shellupdater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultRepo    = "cyi13/dsh-shell"
	defaultWebBase = "https://github.com"
)

// State 是桌面壳更新器的可观测状态。
type State struct {
	CurrentVersion  string    `json:"currentVersion"`
	LatestVersion   string    `json:"latestVersion"`
	ReleaseURL      string    `json:"releaseUrl,omitempty"`
	AssetName       string    `json:"assetName,omitempty"`
	UpdateAvailable bool      `json:"updateAvailable"`
	ManualOnly      bool      `json:"manualOnly"`
	Checking        bool      `json:"checking"`
	Downloading     bool      `json:"downloading"`
	Progress        int       `json:"progress"`
	ReadyToInstall  bool      `json:"readyToInstall"`
	Installing      bool      `json:"installing"`
	LastCheck       time.Time `json:"lastCheck"`
	LastError       string    `json:"lastError,omitempty"`
}

// Updater 负责检查、下载并安装 DshShell 桌面壳更新。
type Updater struct {
	mu      sync.Mutex
	state   State
	repo    string
	webBase string
	goos    string
	goarch  string
	client  *http.Client
	onState func(State)

	// 仅在进程内存中保留当前检查到的下载地址与缓存路径，不暴露给前端。
	assetURL    string
	checksumURL string
	cachedPath  string
	cacheDir    string
}

// New 创建一个指向默认 GitHub 仓库的桌面壳更新器。
func New(currentVersion string, onState func(State)) *Updater {
	return &Updater{
		state: State{
			CurrentVersion: trimV(currentVersion),
		},
		repo:    DefaultRepo,
		webBase: defaultWebBase,
		goos:    runtime.GOOS,
		goarch:  runtime.GOARCH,
		client:  &http.Client{Timeout: 20 * time.Second},
		onState: onState,
	}
}

// StateSnapshot 返回当前状态的副本。
func (u *Updater) StateSnapshot() State {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.state
}

func (u *Updater) notifyLocked() {
	if u.onState != nil {
		u.onState(u.state)
	}
}

// CleanupOldArtifacts 清理上一次原地替换遗留的备份文件。
func (u *Updater) CleanupOldArtifacts() {
	cleanupOldArtifacts()
}

// Check 通过 GitHub releases/latest 重定向查询最新正式版本，并用 HEAD 探测当前平台自更新资产。
func (u *Updater) Check(ctx context.Context) error {
	u.mu.Lock()
	if u.state.Checking || u.state.Downloading || u.state.Installing {
		u.mu.Unlock()
		return nil
	}
	u.state.Checking = true
	u.state.LastError = ""
	u.notifyLocked()
	webBase := strings.TrimRight(u.webBase, "/")
	repo := u.repo
	currentVersion := u.state.CurrentVersion
	userAgent := "DshShell/" + currentVersion
	goos, goarch := u.goos, u.goarch
	u.mu.Unlock()

	noRedirect := u.noRedirectClient()
	latestURL := fmt.Sprintf("%s/%s/releases/latest", webBase, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, latestURL, nil)
	if err != nil {
		return u.failCheck(err)
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := noRedirect.Do(req)
	if err != nil {
		return u.failCheck(fmt.Errorf("检查桌面端更新失败：%w", err))
	}
	resp.Body.Close()

	var tag, latest, releaseURL, assetName, assetURL, checksumURL string
	var available, manualOnly bool

	switch {
	case isRedirect(resp.StatusCode):
		loc := resp.Header.Get("Location")
		tag, releaseURL = parseReleaseTag(webBase, repo, loc)
		latest = trimV(tag)
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound:
		// 仓库尚未创建任何正式 Release。
	default:
		return u.failCheck(fmt.Errorf("检查桌面端更新失败：GitHub 返回 HTTP %d", resp.StatusCode))
	}

	if latest != "" && semverGt(latest, currentVersion) {
		if wantName, ok := assetNameFor(goos, goarch, latest); ok {
			assetName = wantName
			candAsset := fmt.Sprintf("%s/%s/releases/download/%s/%s", webBase, repo, url.PathEscape(tag), url.PathEscape(wantName))
			candHash := candAsset + ".sha256"
			hasAsset, err := headExists(ctx, noRedirect, candAsset, userAgent)
			if err != nil {
				return u.failCheck(fmt.Errorf("检查更新包状态失败：%w", err))
			}
			hasHash := false
			if hasAsset {
				hasHash, err = headExists(ctx, noRedirect, candHash, userAgent)
				if err != nil {
					return u.failCheck(fmt.Errorf("检查校验文件状态失败：%w", err))
				}
			}
			if hasAsset && hasHash {
				assetURL = candAsset
				checksumURL = candHash
				available = true
			} else {
				manualOnly = true
			}
		} else {
			manualOnly = true
		}
	}

	u.mu.Lock()
	u.state.Checking = false
	u.state.LastCheck = time.Now()
	u.state.LastError = ""
	u.state.LatestVersion = latest
	u.state.ReleaseURL = releaseURL
	u.state.AssetName = assetName
	u.state.UpdateAvailable = available
	u.state.ManualOnly = manualOnly
	if u.assetURL != assetURL {
		u.state.ReadyToInstall = false
		u.state.Progress = 0
		u.cachedPath = ""
	}
	u.assetURL = assetURL
	u.checksumURL = checksumURL
	u.notifyLocked()
	u.mu.Unlock()
	return nil
}

func (u *Updater) failCheck(err error) error {
	u.mu.Lock()
	u.state.Checking = false
	u.state.LastError = err.Error()
	u.notifyLocked()
	u.mu.Unlock()
	return err
}

// Download 下载并校验当前平台安装包；若已有通过校验的本地缓存则直接复用。
func (u *Updater) Download(ctx context.Context) (string, error) {
	u.mu.Lock()
	if u.state.Downloading || u.state.Installing {
		u.mu.Unlock()
		return "", errors.New("桌面端更新正在进行中")
	}
	if !u.state.UpdateAvailable || u.assetURL == "" || u.checksumURL == "" {
		u.mu.Unlock()
		return "", errors.New("当前没有可下载的桌面端更新")
	}
	version := u.state.LatestVersion
	assetName := u.state.AssetName
	assetURL := u.assetURL
	checksumURL := u.checksumURL
	userAgent := "DshShell/" + u.state.CurrentVersion
	u.state.Downloading = true
	u.state.Progress = 0
	u.state.LastError = ""
	u.notifyLocked()
	u.mu.Unlock()

	fail := func(err error) (string, error) {
		u.mu.Lock()
		u.state.Downloading = false
		u.state.ReadyToInstall = false
		u.state.LastError = err.Error()
		u.notifyLocked()
		u.mu.Unlock()
		return "", err
	}

	expectedHash, err := u.fetchChecksum(ctx, checksumURL, userAgent)
	if err != nil {
		return fail(err)
	}

	baseDir, err := u.resolveCacheDir()
	if err != nil {
		return fail(fmt.Errorf("定位更新缓存目录失败：%w", err))
	}
	targetDir := filepath.Join(baseDir, version)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return fail(fmt.Errorf("创建更新缓存目录失败：%w", err))
	}
	finalPath := filepath.Join(targetDir, assetName)

	// 若缓存文件已存在且 SHA256 校验通过，直接复用避免重复下载。
	if ok, _ := verifyFileSHA256(finalPath, expectedHash); ok {
		u.mu.Lock()
		u.state.Downloading = false
		u.state.Progress = 100
		u.state.ReadyToInstall = true
		u.state.LastError = ""
		u.cachedPath = finalPath
		u.notifyLocked()
		u.mu.Unlock()
		return finalPath, nil
	}

	// 下载大文件单独使用较长超时，避免沿用查询的短超时。
	dlClient := u.downloadClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := dlClient.Do(req)
	if err != nil {
		return fail(fmt.Errorf("下载桌面端更新失败：%w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Errorf("下载桌面端更新失败：HTTP %d", resp.StatusCode))
	}

	partPath := finalPath + ".part"
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fail(fmt.Errorf("创建临时更新文件失败：%w", err))
	}

	hasher := sha256.New()
	var written int64
	total := resp.ContentLength
	lastPct := -1
	buf := make([]byte, 32*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				_ = os.Remove(partPath)
				return fail(fmt.Errorf("写入更新文件失败：%w", werr))
			}
			_, _ = hasher.Write(buf[:n])
			written += int64(n)
			if total > 0 {
				pct := int(written * 100 / total)
				if pct > 100 {
					pct = 100
				}
				if pct != lastPct && (pct == 100 || pct-lastPct >= 5) {
					lastPct = pct
					u.mu.Lock()
					u.state.Progress = pct
					u.notifyLocked()
					u.mu.Unlock()
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			_ = os.Remove(partPath)
			return fail(fmt.Errorf("读取更新文件失败：%w", rerr))
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(partPath)
		return fail(fmt.Errorf("关闭更新文件失败：%w", err))
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualHash, expectedHash) {
		_ = os.Remove(partPath)
		return fail(fmt.Errorf("更新包 SHA256 校验失败（期望 %s，实际 %s）", expectedHash[:12], actualHash[:12]))
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		return fail(fmt.Errorf("保存更新包失败：%w", err))
	}

	u.mu.Lock()
	u.state.Downloading = false
	u.state.Progress = 100
	u.state.ReadyToInstall = true
	u.state.LastError = ""
	u.cachedPath = finalPath
	u.notifyLocked()
	u.mu.Unlock()
	return finalPath, nil
}

// InstallAndScheduleRestart 原地替换当前应用并拉起等待旧进程退出后重启的助手。
// 返回 nil 后调用方应立即触发正常退出（走 ServiceShutdown 清理子进程）。
func (u *Updater) InstallAndScheduleRestart(packagePath string) error {
	u.mu.Lock()
	if u.state.Installing {
		u.mu.Unlock()
		return errors.New("正在安装桌面端更新")
	}
	if packagePath == "" {
		packagePath = u.cachedPath
	}
	if packagePath == "" {
		u.mu.Unlock()
		return errors.New("更新包尚未下载")
	}
	u.state.Installing = true
	u.state.LastError = ""
	u.notifyLocked()
	u.mu.Unlock()

	if err := applyAndScheduleRestart(packagePath); err != nil {
		u.mu.Lock()
		u.state.Installing = false
		u.state.LastError = err.Error()
		u.notifyLocked()
		u.mu.Unlock()
		return err
	}
	return nil
}

func (u *Updater) fetchChecksum(ctx context.Context, rawURL, userAgent string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := u.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载校验文件失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载校验文件失败：HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", fmt.Errorf("读取校验文件失败：%w", err)
	}
	return parseSHA256(string(data))
}

func (u *Updater) resolveCacheDir() (string, error) {
	if u.cacheDir != "" {
		return u.cacheDir, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "dsh-desktop", "updates"), nil
}

func (u *Updater) noRedirectClient() *http.Client {
	cp := *u.client
	cp.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cp
}

func (u *Updater) downloadClient() *http.Client {
	cp := *u.client
	cp.Timeout = 10 * time.Minute
	return &cp
}

func isRedirect(code int) bool {
	return code == http.StatusMovedPermanently ||
		code == http.StatusFound ||
		code == http.StatusSeeOther ||
		code == http.StatusTemporaryRedirect ||
		code == http.StatusPermanentRedirect
}

func parseReleaseTag(webBase, repo, location string) (tag, releaseURL string) {
	if location == "" {
		return "", ""
	}
	u, err := url.Parse(location)
	if err != nil {
		return "", ""
	}
	const marker = "/releases/tag/"
	idx := strings.Index(u.Path, marker)
	if idx < 0 {
		return "", ""
	}
	rawTag := strings.Trim(u.Path[idx+len(marker):], "/")
	if rawTag == "" || strings.Contains(rawTag, "/") {
		return "", ""
	}
	if decoded, err := url.PathUnescape(rawTag); err == nil {
		rawTag = decoded
	}
	if u.Scheme == "" {
		releaseURL = fmt.Sprintf("%s/%s/releases/tag/%s", webBase, repo, url.PathEscape(rawTag))
	} else {
		releaseURL = location
	}
	return rawTag, releaseURL
}

func headExists(ctx context.Context, client *http.Client, targetURL, userAgent string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK || isRedirect(resp.StatusCode) {
		return true, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, fmt.Errorf("GitHub 返回 HTTP %d", resp.StatusCode)
}

func assetNameFor(goos, goarch, version string) (string, bool) {
	switch goos + "/" + goarch {
	case "darwin/arm64":
		return fmt.Sprintf("DshShell-%s-macos-arm64.zip", version), true
	case "windows/amd64":
		return fmt.Sprintf("DshShell-%s-windows-amd64.exe", version), true
	default:
		return "", false
	}
}

func parseSHA256(content string) (string, error) {
	fields := strings.Fields(content)
	if len(fields) == 0 {
		return "", errors.New("校验文件为空")
	}
	sum := strings.ToLower(fields[0])
	if len(sum) != 64 {
		return "", errors.New("校验文件格式无效")
	}
	if _, err := hex.DecodeString(sum); err != nil {
		return "", errors.New("校验文件包含非法十六进制字符")
	}
	return sum, nil
}

func verifyFileSHA256(path, expected string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expected), nil
}

func trimV(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

// semverGt 判断版本 a 是否严格高于版本 b（忽略前导 v）。
func semverGt(a, b string) bool {
	a, b = trimV(a), trimV(b)
	if a == "" || b == "" || a == b {
		return false
	}
	pa, pb := parseCoreVersion(a), parseCoreVersion(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	aPre, bPre := prereleasePart(a), prereleasePart(b)
	if aPre == "" && bPre != "" {
		return true
	}
	if aPre != "" && bPre == "" {
		return false
	}
	return aPre > bPre
}

func parseCoreVersion(v string) [3]int {
	var out [3]int
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v = v[:i]
	}
	for i, part := range strings.Split(v, ".") {
		if i >= 3 {
			break
		}
		out[i], _ = strconv.Atoi(part)
	}
	return out
}

func prereleasePart(v string) string {
	if i := strings.IndexByte(v, '-'); i >= 0 {
		return v[i+1:]
	}
	return ""
}

func checkWritableDir(dir string) error {
	f, err := os.CreateTemp(dir, ".dshshell-writecheck-*")
	if err != nil {
		return fmt.Errorf("应用目录无写入权限（%s），请从发布页手动更新：%w", dir, err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}
