package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/agentgw"
)

func TestSessionChannelReceiptIsolation(t *testing.T) {
	s, err := agentgw.OpenReceipts(t.TempDir() + "/receipts.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	calls := 0
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(202); w.Write([]byte("private")) })
	id := agentgw.CallerIdentity{UserID: "u", RootID: "r", SessionKey: "session", Role: agentgw.RoleChat}
	run := func(body string, code int) {
		t.Helper()
		req := httptest.NewRequest("POST", "http://localhost/local/api/agent/tasks?root=r", strings.NewReader(body))
		req.Header.Set(requestIDHeader, "intent-1")
		rec := httptest.NewRecorder()
		serveSessionRequest(rec, req, id, s, h)
		if rec.Code != code || code == 409 && strings.Contains(rec.Body.String(), "private") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	run("first", 202)
	id.Agent = "dsh"
	run("first", 409)
	run("changed", 409)
	id.SessionKey = "second"
	run("first", 202)
	if calls != 2 {
		t.Fatal("duplicate write")
	}
}
