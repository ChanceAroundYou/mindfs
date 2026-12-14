//go:build windows

package main

import (
	"fmt"
	"log"
	"time"

	"github.com/jchv/go-webview2"

	"mindfs/internal/brand"
)

// 拉起/等待服务，并在页面就绪后导航。窗口重建时会被同一个窗口代际重新调用。

func (s *desktopShellState) startServiceAndWait(gen uint64) {
	if s.stale(gen) {
		return
	}
	if serverRunning(s.cfg.Addr, s.cfg.UseTLS) {
		s.openApp(gen)
		go s.watchService(gen)
		return
	}
	if err := startDesktopService(s.cfg.LogPath); err != nil {
		log.Printf("[desktop] start service: %v", err)
	}
	if !waitForDesktopHealth(func() bool { return serverRunning(s.cfg.Addr, s.cfg.UseTLS) }, desktopServiceTimeout) {
		// 等待页本身带 3 秒刷新；这里再换成错误页，把日志路径摆出来。
		s.withCurrent(gen, func(wv webview2.WebView) {
			wv.SetHtml(desktopErrorPage(s.cfg, fmt.Errorf("%s 内没有等到服务就绪", desktopServiceTimeout)))
		})
		return
	}
	s.openApp(gen)
	go s.watchService(gen)
}

// watchService 只做一件事：健康从「断」变「通」时重新加载页面。
// 服务进程被更新/崩溃拉起后，旧页面里的 WS 已经失效，导航一遍是最省心的恢复方式。
func (s *desktopShellState) watchService(gen uint64) {
	healthy := true
	ticker := time.NewTicker(desktopSuperviseEvery)
	defer ticker.Stop()
	for range ticker.C {
		if s.stale(gen) {
			return
		}
		up := serverRunning(s.cfg.Addr, s.cfg.UseTLS)
		if up && !healthy {
			s.openApp(gen)
		}
		healthy = up
	}
}

func (s *desktopShellState) openApp(gen uint64) {
	name := fetchDesktopNodeName(s.cfg)
	s.withCurrent(gen, func(wv webview2.WebView) {
		if name != "" {
			// 服务端节点名只提供后缀，窗口标题前缀始终是产品名。
			wv.SetTitle(brand.Title(name))
		}
		wv.Navigate(s.cfg.appURL())
	})
}
