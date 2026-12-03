package controlsync

import (
	"net/http"
	"strings"
)

// DomainForPath 把（已剥掉部署前缀的）请求路径映射到同步域。
//
// 只映射真正会改控制面数据的路径：/api/auth 登录会动 users.json 的登录时间，但它不是
// 「账户变更」，把它算进 users 域会让每次登录都产生一条同步记录。web-push、节点自述、
// 应用更新这些属于本机状态，不参与同步。
func DomainForPath(path string) (string, bool) {
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "", false
	}
	for _, m := range capturePathTable {
		if path == m.prefix || strings.HasPrefix(path, m.prefix+"/") {
			return m.domain, true
		}
	}
	return "", false
}

var capturePathTable = []struct {
	prefix string
	domain string
}{
	{prefix: "/api/users", domain: DomainUsers},
	{prefix: "/api/preferences", domain: DomainPreferences},
	{prefix: "/api/nodes", domain: DomainNodes},
	{prefix: "/api/prompts", domain: DomainPrompts},
	{prefix: "/api/pins", domain: DomainPins},
	{prefix: "/api/workflows", domain: DomainWorkflows},
}

func isReadMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

// statusWriter 记录响应状态码，其余行为原样透传。
type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(p)
}

// Unwrap 让 http.ResponseController 还能拿到底层 writer（Flush / Hijack 等）。
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
