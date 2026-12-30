//go:build darwin && cgo

package main

/*
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#include <stdbool.h>

extern bool dshShouldCancelNavigation(long navType, bool hasTargetFrame, bool isMainFrame);
extern bool dshHardenWindowWebView(void *nsWindowPtr);
*/
import "C"

import "github.com/wailsapp/wails/v3/pkg/application"

func shouldCancelWebViewNavigation(navType int, hasTargetFrame, isMainFrame bool) bool {
	return bool(C.dshShouldCancelNavigation(C.long(navType), C.bool(hasTargetFrame), C.bool(isMainFrame)))
}

// hardenMainWebView 禁用主窗口 WKWebView 的前进/后退导航、滑动手势与捏合缩放，
// 避免误触后退键或手势导致退回启动页并整页刷新，同时保持 DSH 内部快捷键不受影响。
// 该函数幂等，可安全重复调用。
func hardenMainWebView(window application.Window) {
	if window == nil {
		return
	}
	native := window.NativeWindow()
	if native == nil {
		return
	}
	C.dshHardenWindowWebView(native)
}
