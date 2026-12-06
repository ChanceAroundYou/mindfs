package main

import (
	"strings"
	"testing"
)

// 托盘对话框的输入校验必须在关对话框之前就挡住所有 net.SplitHostPort 放过去的
// 非法形状：":7331"、"127.0.0.1:abc"、"127.0.0.1:70000" 在 SplitHostPort 眼里
// 全合法，写进 config.addr 之后要等到服务启动才报 missing port / too many colons，
// 而那时用户已经看不到自己输入了什么。
func TestResolveListenAddrAccepts(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "ipv4 wildcard kept", in: "0.0.0.0:7331", want: "0.0.0.0:7331"},
		{name: "ipv4 loopback kept", in: "127.0.0.1:7331", want: "127.0.0.1:7331"},
		{name: "hostname kept", in: "localhost:7331", want: "localhost:7331"},
		{name: "surrounding whitespace trimmed", in: "  127.0.0.1:8080  ", want: "127.0.0.1:8080"},
		// 方括号必须留住：deploy.NormalizeListenAddr 负责补回，缺了它 net.Listen 绑不上。
		{name: "bracketed ipv6 loopback keeps brackets", in: "[::1]:7331", want: "[::1]:7331"},
		{name: "bracketed ipv6 wildcard keeps brackets", in: "[::]:7331", want: "[::]:7331"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveListenAddr(c.in)
			if err != nil {
				t.Fatalf("resolveListenAddr(%q) returned error %v, want %q", c.in, err, c.want)
			}
			if got != c.want {
				t.Fatalf("resolveListenAddr(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestResolveListenAddrRejects(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantMsg string // 错误信息里的关键片段；校验失败必须给出可行动的提示
	}{
		{name: "empty rejected", in: "", wantMsg: "地址不能为空"},
		{name: "whitespace only rejected", in: "   ", wantMsg: "地址不能为空"},
		{name: "missing port rejected", in: "127.0.0.1", wantMsg: "host:port"},
		// 空 host：SplitHostPort 认为合法，必须自己挡。
		{name: "empty host rejected", in: ":7331", wantMsg: "host 不能为空"},
		{name: "bracketed empty host rejected", in: "[]:7331", wantMsg: "host 不能为空"},
		// 非数字端口与超范围端口：SplitHostPort 同样认为合法。
		{name: "non-numeric port rejected", in: "127.0.0.1:abc", wantMsg: "端口必须是数字"},
		{name: "empty port rejected", in: "127.0.0.1:", wantMsg: "端口必须是数字"},
		{name: "port above range rejected", in: "127.0.0.1:70000", wantMsg: "端口超出范围"},
		{name: "zero port rejected", in: "127.0.0.1:0", wantMsg: "端口超出范围"},
		{name: "negative port rejected", in: "127.0.0.1:-1", wantMsg: "端口超出范围"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveListenAddr(c.in)
			if err == nil {
				t.Fatalf("resolveListenAddr(%q) = %q, want error", c.in, got)
			}
			if !strings.Contains(err.Error(), c.wantMsg) {
				t.Fatalf("resolveListenAddr(%q) error = %q, want it to contain %q", c.in, err.Error(), c.wantMsg)
			}
			if got != "" {
				t.Fatalf("resolveListenAddr(%q) returned %q alongside error", c.in, got)
			}
		})
	}
}

// 落盘键名是 addrConfigKey="addr"：服务/桌面壳/托盘都从这一处读监听地址，
// 键名写错不会报错，只会「保存成功但地址没变」。
func TestApplyListenAddrWritesAddrKey(t *testing.T) {
	doc := map[string]any{"addr": "10.0.0.5:7000"}
	got, err := applyListenAddr(doc, "0.0.0.0:7332")
	if err != nil {
		t.Fatalf("applyListenAddr: %v", err)
	}
	if got != "0.0.0.0:7332" {
		t.Fatalf("applyListenAddr returned %q, want %q", got, "0.0.0.0:7332")
	}
	if doc["addr"] != "0.0.0.0:7332" {
		t.Fatalf("doc[addr] = %#v, want normalized value", doc["addr"])
	}
	if addrConfigKey != "addr" {
		t.Fatalf("addrConfigKey = %q, want %q", addrConfigKey, "addr")
	}
}

// 预填的是当前生效值：写死常量的话用户改完一次就再也看不出自己原来在哪。
func TestListenAddrDialogInitial(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "current addr prefilled", in: "10.0.0.5:7000", want: "10.0.0.5:7000"},
		{name: "trimmed", in: "  10.0.0.5:7000  ", want: "10.0.0.5:7000"},
		{name: "empty falls back to default", in: "", want: "0.0.0.0:7331"},
		{name: "whitespace falls back to default", in: "   ", want: "0.0.0.0:7331"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := listenAddrDialogInitial(c.in); got != c.want {
				t.Fatalf("listenAddrDialogInitial(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// 校验失败时 doc 必须原样不动：先写一半再报错会留下一份指向无效端口的 config.addr，
// 而下一次启动才会暴露。
func TestApplyListenAddrLeavesDocUntouchedOnInvalidInput(t *testing.T) {
	for _, in := range []string{"", ":7331", "127.0.0.1:abc", "127.0.0.1:70000"} {
		doc := map[string]any{"addr": "10.0.0.5:7000", "control_sync": map[string]any{"role": "edge"}}
		if _, err := applyListenAddr(doc, in); err == nil {
			t.Fatalf("applyListenAddr(%q) accepted invalid input", in)
		}
		if doc["addr"] != "10.0.0.5:7000" {
			t.Fatalf("applyListenAddr(%q) mutated doc[addr] to %#v", in, doc["addr"])
		}
		if len(doc) != 2 {
			t.Fatalf("applyListenAddr(%q) added keys to doc: %#v", in, doc)
		}
	}
}

func TestApplyListenAddrRejectsNilDoc(t *testing.T) {
	if _, err := applyListenAddr(nil, "0.0.0.0:7331"); err == nil {
		t.Fatal("applyListenAddr(nil doc) accepted, want error")
	}
}
