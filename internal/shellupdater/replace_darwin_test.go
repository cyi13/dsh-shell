//go:build darwin

package shellupdater

import (
	"path/filepath"
	"testing"
)

func TestFindAppBundle(t *testing.T) {
	got, err := findAppBundle("/Applications/DshShell.app/Contents/MacOS/DshShell")
	if err != nil || got != filepath.Clean("/Applications/DshShell.app") {
		t.Fatalf("standard app bundle: got %q err=%v", got, err)
	}
	if _, err := findAppBundle("/tmp/dsh-desktop"); err == nil {
		t.Fatalf("plain binary should not resolve as .app bundle")
	}
}
