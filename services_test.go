package main

import (
	"strings"
	"testing"
)

// TestNavigateChangedJS verifies navigateChangedJS: it only navigates when the
// current URL differs (ShowDsh must not reload an already-live dsh page).
func TestNavigateChangedJS(t *testing.T) {
	js := navigateChangedJS("http://127.0.0.1:3080/")
	for _, want := range []string{
		"dsh-desktop-restarting",
		"location.href!==target",
		"location.replace(target)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("navigateChangedJS missing %q\n%s", want, js)
		}
	}
	if strings.Contains(js, "location.reload()") {
		t.Errorf("navigateChangedJS must not force a reload")
	}
}

// TestNavigateChangedJSQuoting verifies a URL with characters that need escaping in a
// JS string literal is quoted safely (no broken/escapable syntax).
func TestNavigateChangedJSQuoting(t *testing.T) {
	url := `http://127.0.0.1:3080/?token=a"b\c&x=1`
	js := navigateChangedJS(url)
	if !strings.Contains(js, `a\"b\\c&x=1`) {
		t.Errorf("navigateChangedJS did not escape URL properly:\n%s", js)
	}
	// The raw (unescaped) double quote must not appear inside the generated
	// script: strconv.Quote escapes it, otherwise the JS literal breaks.
	if strings.Contains(js, `?token=a"b`) {
		t.Errorf("navigateChangedJS leaked an unescaped quote:\n%s", js)
	}
}

// TestRestartOverlayJS verifies the overlay script only targets http(s) pages
// (never the wails:// splash) and is idempotent.
func TestRestartOverlayJS(t *testing.T) {
	for _, want := range []string{
		"location.protocol !== 'http:' && location.protocol !== 'https:'",
		"dsh-desktop-restarting",
		"dsh 正在重启",
	} {
		if !strings.Contains(restartOverlayJS, want) {
			t.Errorf("restartOverlayJS missing %q", want)
		}
	}
}
