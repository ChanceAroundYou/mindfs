package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// G-ZK 批次 6：删除 rotating local CLI token。
// - /local/api/agent/* 只靠 localGuard（回环+Host+写头），不再要求
//   X-MindFS-Local-CLI-Token；这正是此前二进制替换后文件令牌与进程内存
//   令牌不一致、CLI 全线 403 的根因。
// - worker 控制面白名单豁免改判：回环 + isLocalCLIPath，不再验 token。
// - MINDFS_CALLER_TOKEN 与 control-sync token 不在本批删除范围。

func TestLocalAgentEndpointsDoNotRequireCLIToken(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodGet, "/local/api/agent/whoami", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	h.localAgentCaller(rec, req)
	if rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "local CLI token") {
		t.Fatalf("no-token request must not fail on CLI token, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestIsLocalCLIRequestLoopbackWithoutToken(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	if !h.isLocalCLIRequest(req) {
		t.Fatal("loopback whitelist path must pass without any token")
	}
	req.RemoteAddr = "203.0.113.9:54321"
	if h.isLocalCLIRequest(req) {
		t.Fatal("non-loopback must not pass")
	}
}
