package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestApprovalToolCallerCanDecide(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	for _, key := range []string{callerTokenHeaderName, localHeaderName} {
		a := f.createApprovalAsk(t, "acct-1")
		r := httptest.NewRequest("POST", "/api/pending-asks/"+a.ID+"/answer", strings.NewReader(`{"root_id":"root-1","action":"reject"}`))
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set(key, localHeaderValue)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d", key, w.Code)
		}
	}
}
