package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"mindfs/server/internal/nodeinfo"
)

// replayLocalAgentRequest forwards a gateway request through the in-process
// router so local and remote paths share one implementation (the real /api
// handlers). Caller/local-CLI tokens are stripped before replay.
func (h *HTTPHandler) replayLocalAgentRequest(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	req := httptest.NewRequest(r.Method, path, bytes.NewReader(body))
	req = req.WithContext(withoutChiRouteContext(r.Context()))
	req.RemoteAddr = r.RemoteAddr
	req.Host = r.Host
	for key, values := range r.Header {
		if strings.EqualFold(key, localCLIHeaderName) || strings.EqualFold(key, callerTokenHeaderName) {
			continue
		}
		for _, v := range values {
			req.Header.Add(key, v)
		}
	}
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	for key, values := range rec.Header() {
		for _, v := range values {
			w.Header().Add(key, v)
		}
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// prepareLocalAgentForwardQuery strips gateway-only parameters before
// forwarding. When defaultRoot is set and the call is local, an absent root
// query falls back to the caller's root.
func prepareLocalAgentForwardQuery(rawQuery string, isLocal bool, fallbackRoot string, defaultRoot bool) (string, error) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", errInvalidRequest("invalid query string")
	}
	q.Del("node")
	q.Del("confirm")
	q.Del("reason")
	if isLocal && defaultRoot && strings.TrimSpace(q.Get("root")) == "" && strings.TrimSpace(fallbackRoot) != "" {
		q.Set("root", strings.TrimSpace(fallbackRoot))
	}
	return q.Encode(), nil
}

func localAgentIsLocalTarget(h *HTTPHandler, targetNode string) bool {
	targetNode = strings.TrimSpace(targetNode)
	if targetNode == "" {
		return true
	}
	return targetNode == strings.TrimSpace(h.NodeName) ||
		(strings.TrimSpace(h.NodeID) != "" && targetNode == strings.TrimSpace(h.NodeID))
}

func (h *HTTPHandler) localAgentIsController() bool {
	return h.NodeRole == "" || h.NodeRole == nodeinfo.RoleController
}
