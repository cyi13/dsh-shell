//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#import <objc/runtime.h>
#include <stdbool.h>

static const void *kDshNavGuardKey = &kDshNavGuardKey;

bool dshShouldCancelNavigation(long navType, bool hasTargetFrame, bool isMainFrame) {
    return navType == WKNavigationTypeBackForward && (!hasTargetFrame || isMainFrame);
}

// DshWebViewNavGuard 包装 Wails 原有的 WKNavigationDelegate：
// 1. 拦截主框架的 WKNavigationTypeBackForward（屏蔽键盘 Backspace、鼠标侧键、
//    Cmd+[ / Cmd+Left、右键「返回/前进」等触发的历史回退与刷新）；
// 2. 将所有其他导航回调与崩溃恢复透明转发给 Wails 原 delegate，不改变 DSH 自身快捷键行为。
@interface DshWebViewNavGuard : NSObject <WKNavigationDelegate>
@property (nonatomic, assign) id<WKNavigationDelegate> upstream;
@end

@implementation DshWebViewNavGuard

- (void)webView:(WKWebView *)webView
decidePolicyForNavigationAction:(WKNavigationAction *)navigationAction
decisionHandler:(void (^)(WKNavigationActionPolicy))decisionHandler {
    WKFrameInfo *targetFrame = navigationAction.targetFrame;
    if (dshShouldCancelNavigation((long)navigationAction.navigationType,
                                  targetFrame != nil,
                                  targetFrame != nil && targetFrame.isMainFrame)) {
        decisionHandler(WKNavigationActionPolicyCancel);
        return;
    }
    id<WKNavigationDelegate> upstream = self.upstream;
    if (upstream != nil && [upstream respondsToSelector:_cmd]) {
        [upstream webView:webView
            decidePolicyForNavigationAction:navigationAction
                            decisionHandler:decisionHandler];
        return;
    }
    decisionHandler(WKNavigationActionPolicyAllow);
}

- (BOOL)respondsToSelector:(SEL)aSelector {
    if ([super respondsToSelector:aSelector]) {
        return YES;
    }
    id<WKNavigationDelegate> upstream = self.upstream;
    return upstream != nil && [upstream respondsToSelector:aSelector];
}

- (id)forwardingTargetForSelector:(SEL)aSelector {
    id<WKNavigationDelegate> upstream = self.upstream;
    if (upstream != nil && [upstream respondsToSelector:aSelector]) {
        return upstream;
    }
    return [super forwardingTargetForSelector:aSelector];
}

@end

static WKWebView *dshFindWKWebView(NSView *view) {
    if (view == nil) {
        return nil;
    }
    if ([view isKindOfClass:[WKWebView class]]) {
        return (WKWebView *)view;
    }
    for (NSView *subview in view.subviews) {
        WKWebView *found = dshFindWKWebView(subview);
        if (found != nil) {
            return found;
        }
    }
    return nil;
}

static bool dshHardenWebView(WKWebView *webView) {
    if (webView == nil) {
        return false;
    }
    webView.allowsBackForwardNavigationGestures = NO;
    webView.allowsMagnification = NO;

    id<WKNavigationDelegate> current = webView.navigationDelegate;
    if ([current isKindOfClass:[DshWebViewNavGuard class]]) {
        return true;
    }

    DshWebViewNavGuard *guard = [[DshWebViewNavGuard alloc] init];
    guard.upstream = current;
    objc_setAssociatedObject(webView, kDshNavGuardKey, guard, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    webView.navigationDelegate = guard;
    [guard release];
    return true;
}

bool dshHardenWindowWebView(void *nsWindowPtr) {
    if (nsWindowPtr == NULL) {
        return false;
    }
    __block bool ok = false;
    void (^apply)(void) = ^{
        NSWindow *window = (NSWindow *)nsWindowPtr;
        WKWebView *webView = dshFindWKWebView(window.contentView);
        ok = dshHardenWebView(webView);
    };
    if ([NSThread isMainThread]) {
        apply();
    } else {
        dispatch_sync(dispatch_get_main_queue(), apply);
    }
    return ok;
}
