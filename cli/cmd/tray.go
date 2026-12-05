package main

import (
	"strings"

	"mindfs/internal/brand"
)

// 托盘菜单。2026-11 起托盘只属于**套壳进程**（desktop 模式，跑在登录会话里）：
// 服务进程在 Session 0，托盘图标根本不可见。菜单项按用户可见动作组织，
// 退出只结束壳（服务继续跑），关窗口也只是收进托盘。
//
// ID 从 101 起、退出仍是 101：换掉会与已经装出去的版本行为错乱。
const (
	menuQuitID        = 101
	menuOpenWindowID  = 102
	menuOpenBrowserID = 103
	menuCheckUpdateID = 104
	menuOpenDataDirID = 105
	menuUninstallID   = 106
	menuOpenConsoleID = 107
	menuSetAddrID     = 108
)

// trayOptions 是壳进程提供的动作集合。托盘本身不实现任何业务，
// 只负责把点击转给这些回调 —— 这样 tray_windows.go 不必知道 WebView2 或安装器。
type trayOptions struct {
	Addr        string
	UseTLS      bool
	Label       string // 节点名；悬停提示里显示为「产品名 · 节点名 · 地址」
	Role        string // /health 的 role；未知或取不到时为空，托盘不显示角色
	ConfigPath  string // config.json 路径；设置监听地址后写入此文件
	OpenWindow  func()
	OpenBrowser func()
	OpenConsole func()
	CheckUpdate func()
	OpenDataDir func()
	Uninstall   func()
	SetAddr     func() // 弹原生对话框改 host/port，写 config 并重启本机服务
	Quit        func() // 退出壳进程；不停止服务
}

// trayRoleLabel 用中文列出三种角色。旧主控上报的 control 按 controller 看待，
// 未知值（含空串）不标角色 —— 猜错身份比不显示更糟。
func trayRoleLabel(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "controller", "control":
		return "主控"
	case "worker":
		return "运行节点"
	case "edge":
		return "边控"
	default:
		return ""
	}
}

func trayTooltip(opts trayOptions) string {
	parts := []string{brand.Name()}
	if label := strings.TrimSpace(opts.Label); label != "" {
		parts = append(parts, label)
	}
	if role := trayRoleLabel(opts.Role); role != "" {
		parts = append(parts, role)
	}
	parts = append(parts, opts.Addr)
	return strings.Join(parts, " · ")
}

// 注册图标时给的 uFlags。**NIF_MESSAGE 必须在里面**：少了它 shell 只把图标和悬停提示画出来、
// 却永远不往窗口回调鼠标事件 —— 用户看到的是「图标在、右键没反应」，很容易误判成菜单弹不出来
// 而去改 TrackPopupMenu / 窗口样式，全都不对症。tray_test.go 钉住这一位。
func trayIconFlags() uint32 {
	return nifIcon | nifTip | nifMessage
}

type trayMenuItem struct {
	ID        uint32
	Label     string
	Disabled  bool
	Separator bool
	Default   bool
}

// 顺序就是菜单顺序。角色未知时连只读标题都不放，避免一台还没就绪的机器
// 在托盘里挂着误导性的身份。
func trayMenuItems(opts trayOptions) []trayMenuItem {
	items := []trayMenuItem{}
	if role := trayRoleLabel(opts.Role); role != "" {
		items = append(items, trayMenuItem{Label: "角色：" + role, Disabled: true})
		items = append(items, trayMenuItem{Separator: true})
	}
	return append(items,
		trayMenuItem{ID: menuOpenWindowID, Label: "打开 " + brand.Name(), Default: true},
		trayMenuItem{ID: menuOpenBrowserID, Label: "在浏览器中打开"},
		trayMenuItem{ID: menuSetAddrID, Label: "设置监听地址…"},
		trayMenuItem{Separator: true},
		trayMenuItem{ID: menuCheckUpdateID, Label: "检查更新"},
		trayMenuItem{ID: menuQuitID, Label: "退出"},
	)
}
