//go:build windows

package desktop

import (
	"fmt"
	"os/exec"
	"runtime"
	"syscall"

	webview2 "github.com/jchv/go-webview2"
)

var (
	user32                        = syscall.NewLazyDLL("user32.dll")
	shcore                        = syscall.NewLazyDLL("shcore.dll")
	procSetProcessDpiAwarenessCtx = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware        = user32.NewProc("SetProcessDPIAware")
	procGetDpiForSystem           = user32.NewProc("GetDpiForSystem")
	procGetSystemMetrics          = user32.NewProc("GetSystemMetrics")
	procSetProcessDpiAwareness    = shcore.NewProc("SetProcessDpiAwareness")
)

const (
	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
	processPerMonitorDpiAware            = 2
	smCXScreen                           = 0
	smCYScreen                           = 1
)

// enableHighDPI marks this process as Per-Monitor DPI Aware V2 so Windows renders WebView2
// natively at physical display pixels instead of blurry DWM bitmap stretching.
func enableHighDPI() {
	if procSetProcessDpiAwarenessCtx.Find() == nil {
		if r, _, _ := procSetProcessDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAwareV2); r != 0 {
			return
		}
	}
	if procSetProcessDpiAwareness.Find() == nil {
		if r, _, _ := procSetProcessDpiAwareness.Call(processPerMonitorDpiAware); r == 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

func scaledWindowSize(logicalW, logicalH int) (int, int) {
	dpi := 96
	if procGetDpiForSystem.Find() == nil {
		if r, _, _ := procGetDpiForSystem.Call(); r >= 96 && r <= 480 {
			dpi = int(r)
		}
	}
	w := logicalW * dpi / 96
	h := logicalH * dpi / 96

	if procGetSystemMetrics.Find() == nil {
		if sw, _, _ := procGetSystemMetrics.Call(smCXScreen); sw > 640 {
			maxW := int(sw) * 90 / 100
			if w > maxW {
				w = maxW
			}
		}
		if sh, _, _ := procGetSystemMetrics.Call(smCYScreen); sh > 480 {
			maxH := int(sh) * 88 / 100
			if h > maxH {
				h = maxH
			}
		}
	}
	return w, h
}

// RunWindow launches a native Windows Edge WebView2 desktop window pointing at url.
// It blocks until the user closes the window.
func RunWindow(title, url string, width, height int, debug bool) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	enableHighDPI()
	physW, physH := scaledWindowSize(width, height)

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     debug,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  uint(physW),
			Height: uint(physH),
			IconId: 0,
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("初始化 WebView2 桌面窗口失败（请确认已安装 Microsoft Edge WebView2 Runtime）")
	}
	defer w.Destroy()

	w.SetSize(physW, physH, webview2.HintNone)
	w.Navigate(url)
	w.Run()
	return nil
}

// OpenInBrowser opens url in the default Windows browser (used in --web mode or as fallback).
func OpenInBrowser(url string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}
