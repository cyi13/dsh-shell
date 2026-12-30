package shellupdater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSemverGt(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.3.2", "0.3.1", true},
		{"v0.10.0", "v0.9.9", true},
		{"0.3.1", "0.3.1", false},
		{"0.3.0", "0.3.1", false},
		{"0.3.1", "0.3.1-rc.1", true},
		{"0.3.1-rc.1", "0.3.1", false},
		{"0.3.1-rc.2", "0.3.1-rc.1", true},
		{"", "0.3.1", false},
	}
	for _, tc := range cases {
		if got := semverGt(tc.a, tc.b); got != tc.want {
			t.Errorf("semverGt(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseSHA256(t *testing.T) {
	valid := strings.Repeat("a", 64)
	got, err := parseSHA256(valid + "  DshShell-0.3.2-macos-arm64.zip\n")
	if err != nil || got != valid {
		t.Fatalf("parseSHA256 valid: got %q err=%v", got, err)
	}
	for _, bad := range []string{"", "1234", strings.Repeat("z", 64)} {
		if _, err := parseSHA256(bad); err == nil {
			t.Errorf("parseSHA256(%q) expected error", bad)
		}
	}
}

func TestCheckAndDownloadSuccessAndCacheReuse(t *testing.T) {
	payload := []byte("fake-dshshell-release-payload-for-testing")
	sumBytes := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumBytes[:])

	var downloadHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cyi13/dsh-shell/releases/latest":
			http.Redirect(w, r, srv.URL+"/cyi13/dsh-shell/releases/tag/v0.3.2", http.StatusFound)
		case "/cyi13/dsh-shell/releases/download/v0.3.2/DshShell-0.3.2-macos-arm64.zip":
			if r.Method == http.MethodHead {
				http.Redirect(w, r, srv.URL+"/cdn/app.zip", http.StatusFound)
				return
			}
			http.Redirect(w, r, srv.URL+"/cdn/app.zip", http.StatusFound)
		case "/cdn/app.zip":
			downloadHits.Add(1)
			_, _ = w.Write(payload)
		case "/cyi13/dsh-shell/releases/download/v0.3.2/DshShell-0.3.2-macos-arm64.zip.sha256":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusFound)
				return
			}
			_, _ = w.Write([]byte(sumHex + "  DshShell-0.3.2-macos-arm64.zip\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u := New("0.3.1", nil)
	u.webBase = srv.URL
	u.goos = "darwin"
	u.goarch = "arm64"
	u.cacheDir = t.TempDir()

	if err := u.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	st := u.StateSnapshot()
	if !st.UpdateAvailable || st.ManualOnly || st.LatestVersion != "0.3.2" || st.AssetName != "DshShell-0.3.2-macos-arm64.zip" {
		t.Fatalf("unexpected state after Check: %+v", st)
	}

	path1, err := u.Download(context.Background())
	if err != nil {
		t.Fatalf("Download 1 failed: %v", err)
	}
	if _, err := os.Stat(path1); err != nil {
		t.Fatalf("downloaded file missing: %v", err)
	}
	st = u.StateSnapshot()
	if !st.ReadyToInstall || st.Progress != 100 || downloadHits.Load() != 1 {
		t.Fatalf("unexpected state after Download 1: %+v hits=%d", st, downloadHits.Load())
	}

	// 二次调用应直接命中已校验缓存，不再重复拉取二进制。
	path2, err := u.Download(context.Background())
	if err != nil || path2 != path1 || downloadHits.Load() != 1 {
		t.Fatalf("cache reuse failed: path2=%q err=%v hits=%d", path2, err, downloadHits.Load())
	}
}

func TestDownloadRejectsBadChecksum(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cyi13/dsh-shell/releases/latest":
			http.Redirect(w, r, srv.URL+"/cyi13/dsh-shell/releases/tag/v0.3.2", http.StatusFound)
		case "/cyi13/dsh-shell/releases/download/v0.3.2/DshShell-0.3.2-windows-amd64.exe":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusFound)
				return
			}
			_, _ = w.Write([]byte("corrupted-bytes"))
		case "/cyi13/dsh-shell/releases/download/v0.3.2/DshShell-0.3.2-windows-amd64.exe.sha256":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusFound)
				return
			}
			_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  DshShell-0.3.2-windows-amd64.exe\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cache := t.TempDir()
	u := New("0.3.1", nil)
	u.webBase = srv.URL
	u.goos = "windows"
	u.goarch = "amd64"
	u.cacheDir = cache

	if err := u.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if _, err := u.Download(context.Background()); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("expected SHA256 mismatch error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "0.3.2", "DshShell-0.3.2-windows-amd64.exe")); !os.IsNotExist(err) {
		t.Fatalf("corrupted file must not be saved as final cache")
	}
	if u.StateSnapshot().ReadyToInstall {
		t.Fatalf("ReadyToInstall must stay false on checksum mismatch")
	}
}

func TestCheckMarksManualOnlyWhenAutoUpdateAssetsMissing(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cyi13/dsh-shell/releases/latest" {
			http.Redirect(w, r, srv.URL+"/cyi13/dsh-shell/releases/tag/v0.3.1", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	u := New("0.1.0", nil)
	u.webBase = srv.URL
	u.goos = "darwin"
	u.goarch = "arm64"
	if err := u.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	st := u.StateSnapshot()
	if st.UpdateAvailable || !st.ManualOnly || st.LatestVersion != "0.3.1" || st.ReleaseURL == "" {
		t.Fatalf("expected ManualOnly=true for release lacking zip/sha256: %+v", st)
	}
}
