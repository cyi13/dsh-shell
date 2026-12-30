package dshproc

import (
	"runtime"
	"strings"
	"testing"
)

// TestURLRegex verifies the URL matcher handles both token and no-token forms.
// Platform-independent (the shell-spawning lifecycle tests live in
// dshproc_unix_test.go, which requires a POSIX shell).
func TestURLRegex(t *testing.T) {
	cases := []struct {
		line string
		url  string
		port string
		ok   bool
	}{
		{"dsh web: http://127.0.0.1:3080/?token=abc123", "http://127.0.0.1:3080/?token=abc123", "3080", true},
		{"dsh web: http://127.0.0.1:3080", "http://127.0.0.1:3080", "3080", true},
		{"dsh web: http://localhost:3199/?token=x-y_z", "http://localhost:3199/?token=x-y_z", "3199", true},
		{"dsh web: http://127.0.0.1:3080 (LAN: ...)", "http://127.0.0.1:3080", "3080", true},
		{"[dsh-clipboard] probe: write=ok", "", "", false},
		{"chrome-devtools-mcp exposes content", "", "", false},
	}
	for _, c := range cases {
		m := URLRe.FindStringSubmatch(c.line)
		if c.ok {
			if m == nil {
				t.Errorf("line %q: expected match, got none", c.line)
				continue
			}
			if m[0] != c.url || m[2] != c.port {
				t.Errorf("line %q: got url=%q port=%q, want url=%q port=%q", c.line, m[0], m[2], c.url, c.port)
			}
		} else if m != nil {
			t.Errorf("line %q: unexpected match %q", c.line, m[0])
		}
	}
}

// TestWithUTF8Locale verifies a GUI-launched app supplies a locale without
// overriding one the caller already chose.
func TestWithUTF8Locale(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not use POSIX locales")
	}
	hasUTF8 := func(env []string) bool {
		for _, entry := range env {
			if strings.HasPrefix(entry, "LANG=") && strings.Contains(entry, "UTF-8") {
				return true
			}
		}
		return false
	}
	empty := []string{"HOME=/tmp"}
	if env := withUTF8Locale(empty); !hasUTF8(env) {
		t.Errorf("no LANG or LC_* set: expected a UTF-8 LANG, got %v", env)
	}
	for _, env := range [][]string{
		{"LANG=C"},
		{"LC_CTYPE=en_US.UTF-8"},
		{"LC_ALL=C.UTF-8"},
	} {
		if got := withUTF8Locale(append([]string(nil), env...)); strings.Join(got, "\x00") != strings.Join(env, "\x00") {
			t.Errorf("existing locale %v: got %v, want unchanged", env, got)
		}
	}
	if env := withUTF8Locale([]string{"LANG="}); !hasUTF8(env) {
		t.Errorf("empty LANG: expected a UTF-8 LANG, got %v", env)
	}
}
