package main

import (
	"embed"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/cyi13/dsh-shell/internal/config"
)

//go:embed all:frontend
var frontendAssets embed.FS

//go:embed build/appicon.png
var appIcon []byte

// setupLogging sends the process log to both stderr and a persistent file so
// that when the app is launched via `open` (Finder/LaunchServices) the stdout
// is not lost and we can diagnose startup issues later. The file location is
// platform-specific (defaultLogPath).
func setupLogging() {
	path := defaultLogPath()
	if path == "" {
		log.Printf("[desktop] setupLogging: no default log path")
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("[desktop] setupLogging: mkdir %s: %v", path, err)
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Printf("[desktop] setupLogging: open %s: %v", path, err)
		return
	}
	log.SetOutput(io.MultiWriter(os.Stderr, f))
	log.Printf("[desktop] log file: %s", path)
}

// augmentPath prepends platform-specific directories where dsh/npm/pnpm/node
// typically live. When the app is launched via `open` (Finder / LaunchServices)
// on macOS it does NOT inherit the shell's PATH, so exec.LookPath("dsh") would
// otherwise fail. On Windows the inherited PATH already covers the npm global
// bin; extraPathDirs returns the platform list.
func augmentPath() {
	extra := extraPathDirs()
	if len(extra) == 0 {
		log.Printf("[desktop] PATH untouched (dsh=%v npm=%v)",
			execLookPathOK("dsh"), execLookPathOK("npm"))
		return
	}
	current := os.Getenv("PATH")
	seen := map[string]bool{}
	for _, p := range filepath.SplitList(current) {
		seen[p] = true
	}
	var parts []string
	for _, p := range extra {
		if !seen[p] {
			parts = append(parts, p)
			seen[p] = true
		}
	}
	if current != "" {
		parts = append(parts, current)
	}
	os.Setenv("PATH", strings.Join(parts, string(os.PathListSeparator)))
	log.Printf("[desktop] augmented PATH (dsh=%v npm=%v)",
		execLookPathOK("dsh"), execLookPathOK("npm"))
}

func execLookPathOK(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// externalLinkMessagePrefix marks a raw WebView message that hands an HTTP(S)
// URL to the system browser (see externalLinkBridgeJS).
const externalLinkMessagePrefix = "dsh-desktop:open:"

// handleRawMessage receives messages from page scripts that are not part of
// the Wails runtime. The dsh page is served by the dsh HTTP server rather than
// the asset server, so it has no runtime bridge; it reaches the shell through
// WKWebView's "external" message handler instead. Only the external-link
// hand-off is understood here; anything else is ignored.
func handleRawMessage(_ application.Window, message string, _ *application.OriginInfo) {
	target := strings.TrimPrefix(message, externalLinkMessagePrefix)
	if target == message {
		return
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		log.Printf("[desktop] external link rejected: %q", target)
		return
	}
	if err := application.Get().Browser.OpenURL(u.String()); err != nil {
		log.Printf("[desktop] open external link: %v", err)
		return
	}
	// Log the host only: a dsh URL can carry a one-time token.
	log.Printf("[desktop] external link opened in the system browser: %s", u.Host)
}

func main() {
	setupLogging()
	augmentPath()
	cfg, err := config.Load()
	if err != nil {
		log.Printf("[desktop] config load: %v", err)
	}

	// shellSvc is assigned once the window is created below; the
	// single-instance / deep-link callbacks close over it so a second launch
	// can bring the already-running window back.
	var shellSvc *ShellService

	app := application.New(application.Options{
		Name:        "dsh-desktop",
		Description: "DeepSeek Harness desktop shell",
		Icon:        appIcon,
		Mac: application.MacOptions{
			// Never let the app quit just because its windows were closed.
			// Closing the main window hides it to the tray (when "close to
			// tray" is on) or explicitly quits (when off); closing the last
			// window must never silently kill dsh. Real exits go through the
			// tray "退出" item or Cmd+Q.
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Assets: application.AssetOptions{
			Handler: application.BundledAssetFileServer(frontendAssets),
		},
		// The dsh page is not served by the asset server, so it has no Wails
		// runtime; page scripts reach the shell through WKWebView's "external"
		// message handler instead. Only the external-link hand-off installed
		// by externalLinkBridgeJS is understood.
		RawMessageHandler: handleRawMessage,
		// Single instance: a second launch (double-click, Dock, a dsh:// deep
		// link while already running) is redirected here instead of starting a
		// second shell fighting over the dsh port. The second instance exits
		// itself; we just surface the running window.
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "com.dsh.desktop",
			ExitCode: 0,
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				// A second launch (double-click, Dock, or a dsh:// deep link)
				// was redirected here: surface the already-running window. If
				// the second instance was force-launched with a dsh:// URL
				// (`open -n dsh://…`), v3 appends that URL to Args — forward
				// it so the shell jumps to the requested session.
				deep := ""
				for _, a := range data.Args {
					if len(a) >= 5 && strings.EqualFold(a[:5], "dsh:/") {
						deep = a
						break
					}
				}
				// The callback may fire before shellSvc is wired (app is still
				// starting); retry briefly, then act.
				go func() {
					for i := 0; i < 60 && shellSvc == nil; i++ {
						time.Sleep(100 * time.Millisecond)
					}
					if shellSvc == nil {
						return
					}
					if deep != "" {
						shellSvc.handleDeepLink(deep)
					} else {
						shellSvc.ShowDsh()
					}
				}()
			},
		},
	})

	// Build a custom application menu that deliberately OMITS v3's default
	// File > Close item (Cmd+W). That default item calls
	// currentWindow.Close() — an unconditional programmatic close that bypasses
	// our WindowClosing hook — which, closing the last window, was the actual
	// cause of "Cmd+W force-quits the app". We handle Cmd+W ourselves via a
	// window key binding below (hide to tray / quit, per the setting).
	mainMenu := app.Menu.New()
	mainMenu.AddRole(application.AppMenu)  // About / Hide / Quit (Cmd+Q)
	mainMenu.AddRole(application.EditMenu) // cut / copy / paste inside dsh
	// 「显示」菜单只保留手动点击入口，不绑定任何 WebView 快捷键（如 Cmd+R /
	// Cmd+Shift+R / Cmd+0/+/- / Ctrl+Cmd+F），避免抢占 DSH 内部快捷键或误触刷新。
	viewMenu := mainMenu.AddSubmenu("显示")
	reload := viewMenu.Add("重新加载 dsh 界面").SetEnabled(false)
	mainMenu.AddRole(application.WindowMenu) // minimise / zoom

	// Start on the embedded splash. ServiceStartup loads the authenticated
	// dsh URL through the native WebView once the child is ready.
	//
	// Start state is left normal here; "start maximised" is applied after the
	// window is actually on screen (see ServiceStartup), because issuing the
	// AppKit zoom before the window is visible does not stick reliably.
	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  "dsh desktop",
		Width:  1280,
		Height: 840,
		URL:    "/",
	})

	// The settings panel lives in its OWN window so the main window never
	// navigates away from dsh: opening settings does not unload the dsh page.
	// It is created lazily on first open (see ShowSettings) and DESTROYED when
	// closed. Keeping it destroyed while not in use matters on macOS: the
	// runtime reopens hidden windows when the Dock icon is clicked with no
	// visible window, so a hidden settings window would pop up alongside the
	// main window on every reopen. With it destroyed there is nothing to pop.
	shellSvc = &ShellService{
		app:    app,
		cfg:    cfg,
		window: window,
	}
	svc := shellSvc

	// Diagnostic: log when the WebView finishes a navigation, so we can tell
	// whether the splash loaded and whether the dsh navigation happened. The
	// same hook re-installs the external link bridge on every new document:
	// the dsh UI keeps the window.open override after its first load, but a
	// reload replaces the document.
	window.OnWindowEvent(events.Mac.WebViewDidFinishNavigation, func(_ *application.WindowEvent) {
		log.Printf("[desktop] WebView navigation finished")
		hardenMainWebView(window)
		// WebView 可能在导航后才执行旧页面排队的遮罩脚本。
		window.ExecJS(clearRestartOverlayJS)
		svc.installExternalLinkBridge()
	})

	// System tray / menu-bar icon: status, open, settings, restart, update,
	// quit; closing the window hides to tray so dsh keeps serving.
	reload.OnClick(func(*application.Context) { svc.reloadDshUI() })
	app.Menu.SetApplicationMenu(mainMenu)
	setupTray(app, window, svc, reload)

	// Intercept Cmd+W ourselves (the v3 default File > Close menu item that
	// used to own Cmd+W is gone — see the custom application menu above). With
	// "close to tray" on, Cmd+W hides the main window to the tray; with it off
	// it quits the app (matching "close = quit").
	window.RegisterKeyBinding("command+w", func(application.Window) {
		svc.mainWindowCloseRequested()
	})

	// Clicking the Dock icon brings the main window back (useful when the
	// window was hidden to the tray via close-to-tray / Cmd+W).
	if svc != nil {
		app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) {
			svc.ShowDsh()
		})
	}

	// The ShellService's ServiceStartup/ServiceShutdown own the dsh child
	// process lifecycle and the auto-update check; register it before Run.
	app.RegisterService(application.NewService(svc))

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
