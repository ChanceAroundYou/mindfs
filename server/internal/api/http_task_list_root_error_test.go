package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// G-ZI：任务详情列表对「root not found」与建任务路径同款诊断。
// 登录态丢失时请求不带 user=，服务端回落主账户；主账户注册表没有这个 root
// 时不能再回裸 400——读路径按既有约定回 404，文案带上账户与节点线索。
func TestTaskListRootNotFoundIs404WithAccountHints(t *testing.T) {
	root := rootfs.NewRootInfo("root", "root", t.TempDir())
	svc := kanban.NewService(strictRootProviderT{root: root})
	h := (&HTTPHandler{AppContext: &AppContext{Kanban: svc}}).Routes()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tasks?root=冰晶智能&user=local", nil)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", rec.Code, rec.Body.String())
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (body %s)", err, rec.Body.String())
	}
	for _, want := range []string{"root not found", "冰晶智能", "user=local", "target node"} {
		if !strings.Contains(body.Error, want) {
			t.Fatalf("error %q missing %q", body.Error, want)
		}
	}
}

// 非 root 错误（参数校验）仍回 400，不能借诊断增强把别的错误也染成 404。
func TestTaskListInvalidLimitStays400(t *testing.T) {
	root := rootfs.NewRootInfo("root", "root", t.TempDir())
	svc := kanban.NewService(strictRootProviderT{root: root})
	h := (&HTTPHandler{AppContext: &AppContext{Kanban: svc}}).Routes()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tasks?root=root&limit=abc", nil)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
}
