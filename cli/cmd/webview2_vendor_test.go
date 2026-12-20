package main

import (
	"os"
	"strings"
	"testing"
)

// 2026-12-10 托盘壳在 pc/hasee 双双 panic：go-webview2 的 COM 回调收到 S_OK 却
// 给了 nil controller / nil environment，直接解引用 vtbl 就崩（chromium.go:190）。
// 上游 master 同样没修，所以仓库把整个包 vendored 进 third_party/ 并打 nil 判空。
// 这里钉住补丁仍在：回调两个 nil 分支 + Embed 失败时不再裸调 Init。

func TestVendoredGoWebview2GuardsNilCallbacks(t *testing.T) {
	src, err := os.ReadFile("../../third_party/go-webview2/pkg/edge/chromium.go")
	if err != nil {
		t.Fatalf("read vendored chromium.go: %v", err)
	}
	body := string(src)

	for _, want := range []string{
		"if env == nil {",
		"if controller == nil {",
		// 两个回调失败时都要把 inited 置 1，否则 Embed 的消息循环永远等不到。
		"atomic.StoreUintptr(&e.inited, 1)",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("vendored chromium.go missing %q：回调 nil 判空被覆盖，壳会在 COM 回调里 panic", want)
		}
	}

	// Embed 的失败路径必须用 nil-safe 的 Init（webview==nil 时直接返回），
	// 否则 Embed 返回 false 后 Init 又解引用 e.webview.vtbl，崩在第二个地方。
	embedIdx := strings.Index(body, "func (e *Chromium) Embed(hwnd uintptr) bool {")
	initIdx := strings.Index(body, "func (e *Chromium) Init(script string) {")
	if embedIdx < 0 || initIdx < 0 || initIdx < embedIdx {
		t.Fatal("vendored chromium.go 结构异常：找不到 Embed/Init")
	}
	embed := body[embedIdx:initIdx]
	if !strings.Contains(embed, "e.Init(") {
		t.Fatal("Embed 必须调用 Init（window.external 初始化脚本）")
	}
	initBody := body[initIdx:]
	if !strings.Contains(initBody, "if e.webview == nil {") {
		t.Fatal("Init 必须在 webview==nil 时直接返回：Embed 失败后不能裸解引用 vtbl")
	}
}
