//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

func newDesktopWebView(cfg desktopShellConfig, width, height int) webview2.WebView {
	return webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  filepath.Join(cfg.StateDir, "shell", "webview2"),
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  cfg.title(),
			Width:  uint(width),
			Height: uint(height),
			IconId: desktopIconResourceID,
		},
	})
}

// desktopBrowserProcessAlive 判断本进程的 WebView2 浏览器进程是否还在。
// 运行时由宿主进程拉起 msedgewebview2.exe，父子关系稳定；快照失败按存活处理，
// 宁可晚重建也不要误杀。
func desktopBrowserProcessAlive(self uint32) bool {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return true
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return true
	}
	for {
		if entry.ParentProcessID == self && strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "msedgewebview2.exe") {
			return true
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			return false
		}
	}
}

func (s *desktopShellState) superviseWebView(gen uint64) {
	ticker := time.NewTicker(desktopWebViewProbeEvery)
	defer ticker.Stop()
	self := uint32(os.Getpid())
	watchWebViewTicks(
		func() bool {
			alive := desktopBrowserProcessAlive(self)
			if alive {
				s.browserSeen.Store(true)
			}
			return alive
		},
		ticker.C,
		desktopWebViewWarmupTicks,
		desktopWebViewMissLimit,
		func() bool { return s.quitting.Load() || s.generation.Load() != gen },
		func() {
			log.Printf("[desktop] WebView2 浏览器进程已退出，重建窗口")
			s.restart.Store(true)
			if wv := s.currentWebView(); wv != nil {
				wv.Dispatch(func() { wv.Terminate() })
			}
		},
	)
}

func desktopWindowSize(cfg desktopShellConfig, scale float64) (width, height int, bounds desktopBounds, hasBounds bool) {
	width = scaleDesktopLength(desktopDefaultWidth, scale)
	height = scaleDesktopLength(desktopDefaultHeight, scale)
	bounds, hasBounds = loadDesktopBounds(cfg.boundsPath())
	if hasBounds {
		physical := boundsToPhysical(bounds, scale)
		width, height = physical.Width, physical.Height
	}
	return width, height, bounds, hasBounds
}

// runDesktopWebView 建窗口 → 跑消息循环，浏览器进程退出后在同一 OS 线程重建。
// 消息循环和窗口必须固定在调用线程上，所以重建也留在这个循环里。
func runDesktopWebView(cfg desktopShellConfig, state *desktopShellState) error {
	rebuilds := 0
	visible := !cfg.StartHidden
	for {
		width, height, bounds, hasBounds := desktopWindowSize(cfg, state.dpiScale)
		wv := newDesktopWebView(cfg, width, height)
		if wv == nil {
			return fmt.Errorf("创建原生窗口失败：WebView2 运行时可能已损坏")
		}
		// 必须在任何导航之前注册：AddScriptToExecuteOnDocumentCreated 只对新文档生效。
		wv.Init(desktopShellInitScript)
		gen := state.attachWebView(wv)
		state.subclass()
		if hasBounds {
			state.restoreBounds(bounds)
		}
		if state.wantVisible.Swap(false) {
			visible = true
		}
		if !visible {
			deskShowWindow.Call(uintptr(wv.Window()), swHide)
		}
		// 窗口先出来，再用等待页顶上：用户看到的是「正在启动」，不是白屏或黑框。
		wv.SetHtml(desktopWaitingPage(cfg))

		go state.startServiceAndWait(gen)
		go state.superviseWebView(gen)

		wv.Run()

		visible = desktopWindowVisible(state.currentHWND())
		state.saveBounds()
		hwnd := state.currentHWND()
		state.detachWebView()
		if hwnd != 0 {
			deskDestroyWindow.Call(hwnd)
		}
		drainDesktopThreadMessages()
		if state.quitting.Load() {
			return nil
		}
		if !state.restart.Swap(false) {
			return nil
		}
		if !state.browserSeen.Load() {
			return fmt.Errorf("WebView2 浏览器进程未能启动，套壳无法显示界面")
		}
		rebuilds++
		if rebuilds > desktopWebViewRebuildLimit {
			return fmt.Errorf("WebView2 浏览器进程反复退出，已重建 %d 次后放弃", desktopWebViewRebuildLimit)
		}
		time.Sleep(desktopWebViewRebuildDelay)
	}
}

func desktopWindowVisible(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	visible, _, _ := deskIsWindowVisible.Call(hwnd)
	return visible != 0
}

// drainDesktopThreadMessages 清掉退出时的 WM_QUIT：销毁旧窗口会 PostQuitMessage，
// 不清掉下一次 Run 的第一条消息就会把它当成退出，重建窗口永远起不来。
func drainDesktopThreadMessages() {
	var msg desktopMsg
	for {
		got, _, _ := deskPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmRemove)
		if got == 0 {
			return
		}
	}
}
