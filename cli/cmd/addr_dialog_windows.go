//go:build windows

package main

import (
	"strings"
	"syscall"
	"unsafe"

	"mindfs/internal/brand"
	"mindfs/internal/configfile"

	"golang.org/x/sys/windows"
)

var (
	dlgUser32         = windows.NewLazySystemDLL("user32.dll")
	dlgKernel32       = windows.NewLazySystemDLL("kernel32.dll")
	dlgProc           = dlgUser32.NewProc("DialogBoxIndirectParamW")
	dlgEndDialogProc  = dlgUser32.NewProc("EndDialog")
	dlgGetDlgItemProc = dlgUser32.NewProc("GetDlgItem")
	dlgGetDlgTextProc = dlgUser32.NewProc("GetDlgItemTextW")
	dlgSetDlgTextProc = dlgUser32.NewProc("SetDlgItemTextW")
	dlgSendMsgProc    = dlgUser32.NewProc("SendMessageW")
)

const (
	dlgIDEdit   = 101
	dlgIDOK     = 1
	dlgIDCancel = 2

	esAutoHScroll = 0x0080
	wsChild       = 0x40000000
	wsVisible     = 0x10000000
	wsTabStop     = 0x00010000
	wsGroup       = 0x00020000
	bsDefPush     = 0x00000001

	wmInitDialog = 0x0110
	wmCommandDlg = 0x0111
	wmCloseDlg   = 0x0010
	emSetSel     = 0x00B1
)

type dlgState struct {
	title   string
	prompt  string
	initial string
	value   string
	ok      bool
}

var activeDlg *dlgState

// showAddrDialog shows a native modal input dialog. Returns (value, ok).
func showAddrDialog(title, prompt, initial string) (string, bool) {
	activeDlg = &dlgState{title: title, prompt: prompt, initial: initial}
	tmpl := buildAddrDialogTemplate(title, prompt)
	ret, _, _ := dlgProc.Call(0, uintptr(unsafe.Pointer(&tmpl[0])), 0, syscall.NewCallback(addrDialogProc), 0)
	_ = ret
	s := activeDlg
	activeDlg = nil
	if s == nil {
		return "", false
	}
	return s.value, s.ok
}

func addrDialogProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	switch msg {
	case wmInitDialog:
		if activeDlg != nil {
			setDlgItemText(hwnd, dlgIDEdit, activeDlg.initial)
			// select all
			h, _, _ := dlgGetDlgItemProc.Call(hwnd, dlgIDEdit)
			if h != 0 {
				dlgSendMsgProc.Call(h, emSetSel, 0, uintptr(^uint32(0)))
			}
		}
		return 1
	case wmCommandDlg:
		id := uint16(wparam & 0xffff)
		switch id {
		case dlgIDOK:
			if activeDlg != nil {
				activeDlg.value = getDlgItemText(hwnd, dlgIDEdit)
				activeDlg.ok = true
			}
			dlgEndDialogProc.Call(hwnd, dlgIDOK)
			return 1
		case dlgIDCancel:
			dlgEndDialogProc.Call(hwnd, dlgIDCancel)
			return 1
		}
	case wmCloseDlg:
		dlgEndDialogProc.Call(hwnd, dlgIDCancel)
		return 1
	}
	return 0
}

func setDlgItemText(hwnd uintptr, id int, value string) {
	ptr, _ := windows.UTF16PtrFromString(value)
	dlgSetDlgTextProc.Call(hwnd, uintptr(id), uintptr(unsafe.Pointer(ptr)))
}

func getDlgItemText(hwnd uintptr, id int) string {
	buf := make([]uint16, 512)
	n, _, _ := dlgGetDlgTextProc.Call(hwnd, uintptr(id), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// buildAddrDialogTemplate builds a DLGTEMPLATE + items in memory.
// Layout units: dialog units (approx). Kept simple: label, edit, OK, Cancel.
func buildAddrDialogTemplate(title, prompt string) []byte {
	// DLGTEMPLATE: style, dwExtendedStyle, cdit, x,y,cx,cy, menu, class, title, font...
	// Easier to use DS_SETFONT style with 8pt MS Shell Dlg.
	const (
		dsModalFrame = 0x80
		dsCenter     = 0x0800
		dsSetFont    = 0x40
		wsPopup      = 0x80000000
		wsCaption    = 0x00C00000
		wsSysMenu    = 0x00080000
		dsShellFont  = dsSetFont | dsCenter | dsModalFrame
	)
	style := uint32(wsPopup | wsCaption | wsSysMenu | dsShellFont)
	// Template header
	w := &dlgBuilder{}
	w.u16(uint16(style & 0xffff))
	w.u16(uint16(style >> 16))
	w.u32(0) // exstyle
	w.u16(4) // cdit
	w.u16(0) // x
	w.u16(0) // y
	w.u16(260)
	w.u16(92)
	w.u16(0) // menu
	w.u16(0) // class
	w.str(title)
	// font (DS_SETFONT / DS_SHELLFONT): pointsize, weight, italic, charset, typeface
	w.u16(9) // point size
	w.str("Segoe UI")

	// Align to DWORD
	w.align4()

	// Item 1: static label
	itemStyle := uint32(wsChild | wsVisible | wsGroup)
	w.item(itemStyle, 0, 10, 10, 240, 16, -1, 0x0082, prompt) // static

	// Item 2: edit
	editStyle := uint32(wsChild | wsVisible | wsTabStop | wsGroup | esAutoHScroll | 0x0080) // WS_BORDER=0x00800000 but in style low word? easier use 0x00800000
	// WS_BORDER is 0x00800000 (high bit of style). We'll set via style dword.
	editStyle = wsChild | wsVisible | wsTabStop | 0x00800000 | esAutoHScroll
	w.item(editStyle, 0, 10, 28, 240, 14, dlgIDEdit, 0x0081, initialOrEmpty(activeDlg))

	// Item 3: OK button
	btnStyle := uint32(wsChild | wsVisible | wsTabStop | bsDefPush)
	w.item(btnStyle, 0, 140, 58, 50, 14, dlgIDOK, 0x0080, "确定")

	// Item 4: Cancel
	btnStyle2 := uint32(wsChild | wsVisible | wsTabStop)
	w.item(btnStyle2, 0, 196, 58, 50, 14, dlgIDCancel, 0x0080, "取消")

	return w.buf
}

func initialOrEmpty(s *dlgState) string {
	if s == nil {
		return ""
	}
	return s.initial
}

type dlgBuilder struct {
	buf []byte
}

func (b *dlgBuilder) u16(v uint16) {
	b.buf = append(b.buf, byte(v), byte(v>>8))
}
func (b *dlgBuilder) u32(v uint32) {
	b.buf = append(b.buf, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
}
func (b *dlgBuilder) str(s string) {
	for _, r := range utf16FromString(s) {
		b.u16(r)
	}
	b.u16(0)
}
func (b *dlgBuilder) align4() {
	for len(b.buf)%4 != 0 {
		b.buf = append(b.buf, 0)
	}
}
func (b *dlgBuilder) item(style, exStyle uint32, x, y, cx, cy, id int16, class uint16, title string) {
	b.align4()
	b.u32(style)
	b.u32(exStyle)
	b.u16(uint16(x))
	b.u16(uint16(y))
	b.u16(uint16(cx))
	b.u16(uint16(cy))
	b.u16(uint16(id))
	// class: 0xffff followed by atom
	b.u16(0xffff)
	b.u16(class)
	// title
	b.str(title)
	// creation data
	b.u16(0)
}

func utf16FromString(s string) []uint16 {
	u, _ := windows.UTF16FromString(s)
	// UTF16FromString includes trailing NUL; strip it because str() adds its own
	if len(u) > 0 && u[len(u)-1] == 0 {
		u = u[:len(u)-1]
	}
	return u
}

// desktopSetListenAddrDialog prompts for host:port, writes config.addr, restarts service.
//
// 解析/校验/归一化全在 addr_dialog.go 的纯函数里（Linux 上有单测钉住）；这里只负责
// 原生对话框、落盘与重启请求三件 Windows 侧的事。
func desktopSetListenAddrDialog(cfg desktopShellConfig) {
	value, ok := showAddrDialog(brand.Name(),
		"监听地址（host:port），例如 0.0.0.0:7331：",
		listenAddrDialogInitial(cfg.Addr))
	if !ok {
		return
	}

	// 先校验再碰文件：校验失败时 config.json 一个字节都不动，且用户立刻看到具体原因
	// （空 host / 非数字端口 / 超范围端口在 net.SplitHostPort 眼里全都合法）。
	if _, err := resolveListenAddr(value); err != nil {
		desktopMessageBox("设置监听地址", "地址无效，未保存：\n\n"+err.Error())
		return
	}

	configPath := strings.TrimSpace(cfg.ConfigPath)
	if configPath == "" {
		configPath = effectiveConfigPath("")
	}
	if configPath == "" {
		desktopMessageBox("设置监听地址", "找不到 config.json 路径，无法保存。")
		return
	}
	if err := configfile.Update(configPath, func(doc map[string]any) error {
		// 写既有的 addr 键（addrConfigKey），不新开一个：服务/桌面壳/托盘都只读这一处。
		if _, err := applyListenAddr(doc, value); err != nil {
			return err
		}
		return nil
	}); err != nil {
		desktopMessageBox("设置监听地址", "写入配置失败："+err.Error())
		return
	}
	// 写完配置后请求重启本机服务；计划任务/桌面壳/托盘后续都从 config.addr 读取。
	if err := restartLocalManagedService(cfg); err != nil {
		desktopMessageBox("设置监听地址", "已保存监听地址："+strings.TrimSpace(value)+"\n\n但重启失败："+err.Error()+"\n\n请手动重启 MindFS 服务。")
		return
	}
	desktopMessageBox("设置监听地址", "已保存监听地址："+strings.TrimSpace(value)+"\n\n本机服务正在重启，新地址稍后生效。")
}
