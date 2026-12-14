package updater

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSemverGt(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.1.2", "0.1.1", true},
		{"0.1.1", "0.1.2", false},
		{"0.1.2-alpha.4", "0.1.2", false}, // prerelease < release
		{"0.1.2", "0.1.2-alpha.4", true},  // release > prerelease
		{"0.1.2-alpha.4", "0.1.2-alpha.3", true},
		{"0.1.1-rc.2", "0.1.2-alpha.4", false}, // alpha.4 has a HIGHER core (0.1.2) than rc.2 (0.1.1)
		{"0.2.0", "0.1.9", true},
		{"1.0.0", "0.9.9", true},
		{"0.1.2-alpha.4", "0.1.2-alpha.4", false}, // equal
		{"0.1.2", "0.1.2", false},                 // equal
	}
	for _, c := range cases {
		if got := semverGt(c.a, c.b); got != c.want {
			t.Errorf("semverGt(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// TestResolveInstallVersion verifies the installer targets the version the
// channel-aware check selected — not the `latest` dist-tag (which may be an
// older stable that would downgrade an alpha-tracked install).
func TestResolveInstallVersion(t *testing.T) {
	u := New("", nil)
	// Simulate a completed alpha-channel check that found 0.1.2-alpha.5.
	u.mu.Lock()
	u.state.LatestVersion = "0.1.2-alpha.5"
	u.mu.Unlock()

	got, err := u.resolveInstallVersion(context.Background())
	if err != nil {
		t.Fatalf("resolveInstallVersion: %v", err)
	}
	if got != "0.1.2-alpha.5" {
		t.Errorf("resolveInstallVersion = %q, want 0.1.2-alpha.5 (the checked alpha version, NOT @latest)", got)
	}
}

// TestRunPostUpdateScript verifies the hook actually runs, with the working
// directory set to DSH_HOME — this is what re-applies local patches that
// `npm install -g` overwrote.
func TestRunPostUpdateScript(t *testing.T) {
	home := t.TempDir()
	u := New(home, nil)
	u.SetPostUpdateScript("echo patched > patched.txt")

	u.runPostUpdate(context.Background())

	b, err := os.ReadFile(filepath.Join(home, "patched.txt"))
	if err != nil {
		t.Fatalf("post-update script did not run in DSH_HOME: %v", err)
	}
	if strings.TrimSpace(string(b)) != "patched" {
		t.Errorf("marker content = %q, want %q", strings.TrimSpace(string(b)), "patched")
	}
	if got := u.StateSnapshot().LastError; got != "" {
		t.Errorf("LastError = %q, want empty on success", got)
	}
}

// TestRunPostUpdateScriptFailureRecorded 确认脚本失败只记录错误，不 panic、
// 也不影响调用方继续重启 dsh。
func TestRunPostUpdateScriptFailureRecorded(t *testing.T) {
	u := New(t.TempDir(), nil)
	u.SetPostUpdateScript("exit 3")

	u.runPostUpdate(context.Background())

	if got := u.StateSnapshot().LastError; !strings.Contains(got, "post-update script failed") {
		t.Errorf("LastError = %q, want it to record the script failure", got)
	}
}

// TestRunPostUpdateScriptDisabled 确认未配置脚本时完全跳过（不启动 shell）。
func TestRunPostUpdateScriptDisabled(t *testing.T) {
	u := New(t.TempDir(), nil)
	u.SetPostUpdateScript("   ")

	u.runPostUpdate(context.Background())

	st := u.StateSnapshot()
	if st.LastError != "" || len(st.Log) != 0 {
		t.Errorf("empty script should be a no-op, got LastError=%q log=%v", st.LastError, st.Log)
	}
}
