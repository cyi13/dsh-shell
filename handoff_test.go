package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cyi13/dsh-shell/internal/dshproc"
)

func TestHandoffSaveAndConsumeOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "handoff.json")
	want := dshproc.HandoffState{
		Pid:       12345,
		Port:      3080,
		URL:       "http://127.0.0.1:3080/?token=testtok",
		Bin:       "/usr/local/bin/dsh",
		LogPath:   "/tmp/dsh.log",
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := saveHandoffAt(path, want); err != nil {
		t.Fatalf("saveHandoffAt: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat handoff: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("handoff perm = %o, want 0600", perm)
	}

	got, ok := consumeHandoffAt(path)
	if !ok {
		t.Fatal("consumeHandoffAt returned false")
	}
	if got.Pid != want.Pid || got.Port != want.Port || got.URL != want.URL || got.LogPath != want.LogPath {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// 交接文件应一次性消费并删除。
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("handoff file should be removed after consume")
	}
	if _, ok := consumeHandoffAt(path); ok {
		t.Fatal("second consume must return false")
	}
}
