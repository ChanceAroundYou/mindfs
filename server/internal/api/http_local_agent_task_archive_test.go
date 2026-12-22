package api

import (
	"net/http"
	"testing"
)

func TestGatewayArchiveRejectsManagedCallers(t *testing.T) {
	f := newGovernanceFixture(t)
	for _, token := range []string{f.workerTok, f.chatTok, f.headless} {
		for _, suffix := range []string{"/archive", "/archive/?node=remote"} {
			rec := f.do(t, http.MethodPost, "/local/api/agent/tasks/"+f.taskID+suffix, token, `{"archived":false}`)
			if rec.Code != http.StatusForbidden {
				t.Errorf("archive%s: got %d", suffix, rec.Code)
			}
		}
	}
}
