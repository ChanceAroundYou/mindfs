package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRetiredTaskActions(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	srv, _ := newLocalAgentApprovalServer(t)
	for _, action := range []string{"pause", "resume"} {
		suffix := "/tasks/" + f.taskID + "/" + action
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, httptest.NewRequest("POST", "/api"+suffix, nil))
		if w.Code != 404 {
			t.Errorf("browser %s: %d", action, w.Code)
		}
		resp, err := http.DefaultClient.Do(localAgentApprovalReq(t, srv, "POST", "/local/api/agent"+suffix, nil))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("local %s: %d", action, resp.StatusCode)
		}
	}
}
