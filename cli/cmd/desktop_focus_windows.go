//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// focusDesktopWindow 让第二个实例把已有窗口叫到前台。
//
// 按标题找窗口不可靠：页面加载完成后标题会换成服务端节点名，和启动时的
// cfg.title() 可能不同，于是「单击图标没反应」。托盘的消息窗口类名是固定的，
// 由它转达；顺带把前台权转交给托盘进程，让 ShowWindow/SetForegroundWindow
// 不受跨进程前台锁限制。
func focusDesktopWindow(title string) {
	if hwnd := findTrayWindow(); hwnd != 0 {
		raiseViaTray(hwnd)
		return
	}
	// 老版本没有托盘消息窗口时按窗口类退回；类名固定，不随标题变。
	if hwnd := findWindowByClass("webview"); hwnd != 0 {
		deskShowWindow.Call(hwnd, swRestore)
		deskSetForeground.Call(hwnd)
		return
	}
	name := windows.StringToUTF16Ptr(title)
	hwnd, _, _ := deskFindWindowW.Call(0, uintptr(unsafe.Pointer(name)))
	if hwnd == 0 {
		return
	}
	deskShowWindow.Call(hwnd, swRestore)
	deskSetForeground.Call(hwnd)
}

func findTrayWindow() uintptr {
	return findWindowByClass(trayWindowClassName)
}

func findWindowByClass(class string) uintptr {
	name := windows.StringToUTF16Ptr(class)
	hwnd, _, _ := deskFindWindowW.Call(uintptr(unsafe.Pointer(name)), 0)
	return hwnd
}

func raiseViaTray(hwnd uintptr) {
	var pid uint32
	deskGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != 0 {
		deskAllowSetForegroundWindow.Call(uintptr(pid))
	}
	trayPostMsgProc.Call(hwnd, uintptr(trayShowMessage), 0, 0)
}
