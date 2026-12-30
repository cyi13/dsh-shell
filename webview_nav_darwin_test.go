//go:build darwin && cgo

package main

import "testing"

func TestShouldCancelWebViewNavigation(t *testing.T) {
	const (
		navLinkActivated = 0  // WKNavigationTypeLinkActivated
		navFormSubmitted = 1  // WKNavigationTypeFormSubmitted
		navBackForward   = 2  // WKNavigationTypeBackForward
		navReload        = 3  // WKNavigationTypeReload
		navOther         = -1 // WKNavigationTypeOther
	)

	cases := []struct {
		name           string
		navType        int
		hasTargetFrame bool
		isMainFrame    bool
		wantCancel     bool
	}{
		{"main-frame back/forward", navBackForward, true, true, true},
		{"nil-frame back/forward", navBackForward, false, false, true},
		{"subframe back/forward", navBackForward, true, false, false},
		{"main-frame other (SetURL)", navOther, true, true, false},
		{"main-frame link click", navLinkActivated, true, true, false},
		{"main-frame form submit", navFormSubmitted, true, true, false},
		{"main-frame reload", navReload, true, true, false},
	}

	for _, tc := range cases {
		if got := shouldCancelWebViewNavigation(tc.navType, tc.hasTargetFrame, tc.isMainFrame); got != tc.wantCancel {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.wantCancel)
		}
	}
}

func TestHardenMainWebViewNilSafe(t *testing.T) {
	hardenMainWebView(nil)
}
