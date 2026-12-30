package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/cyi13/dsh-shell/internal/config"
	"github.com/cyi13/dsh-shell/internal/dshproc"
)

func handoffPath() string {
	return filepath.Join(filepath.Dir(config.Path()), "handoff.json")
}

func saveHandoffAt(path string, h dshproc.HandoffState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func consumeHandoffAt(path string) (dshproc.HandoffState, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return dshproc.HandoffState{}, false
	}
	// 无论解析是否成功都立即删除，避免在磁盘残留认证地址或过期交接状态。
	_ = os.Remove(path)
	var h dshproc.HandoffState
	if err := json.Unmarshal(data, &h); err != nil {
		return dshproc.HandoffState{}, false
	}
	return h, true
}

func saveHandoff(h dshproc.HandoffState) error {
	return saveHandoffAt(handoffPath(), h)
}

func consumeHandoff() (dshproc.HandoffState, bool) {
	return consumeHandoffAt(handoffPath())
}
