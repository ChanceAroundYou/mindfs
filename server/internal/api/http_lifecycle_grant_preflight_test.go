package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/mindfs"
)

func TestLifecycleGrantUnsupportedReturnsProjectRecovery(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeLifecycleGateError(recorder, mindfs.ErrProjectGrantUnsupported)
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	message, _ := body["message"].(string)
	if recorder.Code != http.StatusConflict || body["code"] != "project_grant_unsupported" || !strings.Contains(message, "project conversation") {
		t.Fatalf("response status=%d body=%v", recorder.Code, body)
	}
}
