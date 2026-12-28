package api

import (
	"net/http"
	"testing"
)

func TestRetiredProjectTaskControls(t *testing.T) {
	h := (&HTTPHandler{AppContext: &AppContext{}}).Routes()
	for _, r := range []struct{ method, path string }{{"POST", "project-pilot"}, {"GET", "project-pilot-preflight"}} {
		got := doReq(t, h, r.method, "/api/tasks/t1/"+r.path+"?root_id=a", "{}")
		if got.Code != http.StatusNotFound && got.Code != http.StatusMethodNotAllowed {
			t.Fatalf("retired route returned %d: %s", got.Code, got.Body)
		}
	}
}
