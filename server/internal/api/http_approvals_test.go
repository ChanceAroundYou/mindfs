package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestApprovalToolCallerCannotDecide(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	a := f.createApprovalAsk(t, "acct-1")
	for _, key := range []string{callerTokenHeaderName, localHeaderName} {
		r := httptest.NewRequest("POST", "/api/pending-asks/"+a.ID+"/answer", strings.NewReader(`{"root_id":"root-1","action":"approve"}`))
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set(key, localHeaderValue)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s: %d", key, w.Code)
		}
	}
}
