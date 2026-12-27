package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProjectDefaultCompatibilityWithoutWorkspace(t *testing.T) {
	f := newGovernanceFixture(t)
	for _, body := range []string{
		fmt.Sprintf(`{"root_id":%q,"name":"example","input":"work"}`, f.root.ID),
		fmt.Sprintf(`{"root_id":%q,"name":"example","input":"work","project_default":true}`, f.root.ID),
	} {
		w := httptest.NewRecorder()
		f.handler.handleKanbanTaskCreate(w, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}
