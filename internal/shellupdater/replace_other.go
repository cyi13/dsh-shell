//go:build !darwin && !windows

package shellupdater

import "errors"

func cleanupOldArtifacts() {}

func applyAndScheduleRestart(string) error {
	return errors.New("当前平台暂不支持自动替换，请从发布页手动下载更新")
}
