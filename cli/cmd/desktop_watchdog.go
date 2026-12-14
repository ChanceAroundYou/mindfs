package main

import "time"

// WebView2 浏览器进程退出后，套壳窗口只剩一层原生边框：页面脚本随浏览器/渲染
// 进程一起消失，页面侧没有任何自救机会，必须由进程外的看门狗发现并重建窗口。
// 判定口径是「本进程还有没有 msedgewebview2.exe 子进程」，探测不到连续多个
// 周期就重建（重建流程见 desktop_webview_windows.go）。
const (
	desktopWebViewProbeEvery   = 5 * time.Second
	desktopWebViewWarmupTicks  = 3 // 新环境启动宽限 15s，避免把慢启动误判成死亡
	desktopWebViewMissLimit    = 3 // 连续 15s 看不到浏览器进程才重建
	desktopWebViewRebuildLimit = 3 // 重建本身也有上限，避免运行时坏掉时无限重启
	desktopWebViewRebuildDelay = 2 * time.Second
)

// watchWebViewTicks 驱动一轮看门狗。每收到一个 tick 探测一次；warmup 个 tick
// 内探测失败只观察不计数（一旦探测成功立刻结束宽限），之后连续 missLimit 次
// 探测失败就调用 onDead 并返回。stop 返回 true 时静默退出（窗口已换或正在退出）。
func watchWebViewTicks(probe func() bool, ticks <-chan time.Time, warmup, missLimit int, stop func() bool, onDead func()) {
	if missLimit < 1 {
		missLimit = 1
	}
	grace := warmup
	misses := 0
	for {
		if _, ok := <-ticks; !ok {
			return
		}
		if stop() {
			return
		}
		if probe() {
			grace = 0
			misses = 0
			continue
		}
		if grace > 0 {
			grace--
			continue
		}
		misses++
		if misses >= missLimit {
			onDead()
			return
		}
	}
}
