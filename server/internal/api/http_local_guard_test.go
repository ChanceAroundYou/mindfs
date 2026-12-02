package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mindfs/server/internal/nodeinfo"
)

func TestIsDirectLoopbackRequestRejectsProxiedRequests(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
		want       bool
	}{
		{name: "direct loopback", remoteAddr: "127.0.0.1:5555", want: true},
		{name: "direct ipv6 loopback", remoteAddr: "[::1]:5555", want: true},
		{name: "remote client", remoteAddr: "192.168.1.20:5555", want: false},
		{
			name:       "nginx forwarded for",
			remoteAddr: "127.0.0.1:5555",
			headers:    map[string]string{"X-Forwarded-For": "192.168.1.20"},
			want:       false,
		},
		{
			name:       "nginx real ip",
			remoteAddr: "127.0.0.1:5555",
			headers:    map[string]string{"X-Real-Ip": "192.168.1.20"},
			want:       false,
		},
		{
			name:       "rfc7239 forwarded",
			remoteAddr: "127.0.0.1:5555",
			headers:    map[string]string{"Forwarded": "for=192.168.1.20"},
			want:       false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/node-info", nil)
			r.RemoteAddr = tc.remoteAddr
			for key, value := range tc.headers {
				r.Header.Set(key, value)
			}
			if got := isDirectLoopbackRequest(r); got != tc.want {
				t.Fatalf("isDirectLoopbackRequest() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHandleNodeInfoMarksLocalOnlyForDirectLoopback(t *testing.T) {
	h := &HTTPHandler{NodeID: "home", NodeName: "home", NodeRole: nodeinfo.RoleController}
	for _, tc := range []struct {
		name       string
		remoteAddr string
		headers    map[string]string
		wantLocal  bool
	}{
		{name: "local browser", remoteAddr: "127.0.0.1:49152", wantLocal: true},
		{
			name:       "mobile through nginx",
			remoteAddr: "127.0.0.1:49152",
			headers:    map[string]string{"X-Forwarded-For": "192.168.1.30"},
			wantLocal:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/node-info", nil)
			r.RemoteAddr = tc.remoteAddr
			for key, value := range tc.headers {
				r.Header.Set(key, value)
			}
			w := httptest.NewRecorder()
			h.handleNodeInfo(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d", w.Code)
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := body["local"] == true; got != tc.wantLocal {
				t.Fatalf("local = %v, want %v (body=%s)", body["local"], tc.wantLocal, w.Body.String())
			}
		})
	}
}
