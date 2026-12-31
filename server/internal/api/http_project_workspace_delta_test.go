package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/mindfs"
)

func TestProjectWorkspaceDelta(t *testing.T) {
	view := ProjectWorkspace{RootID: "root", ProjectID: "project", Token: "token", Enabled: true}
	view.Messages = []mindfs.WorkspaceExchange{
		{ID: "old", Sequence: 1, Answer: strings.Repeat("long answer ", 1000)},
		{ID: "active", Sequence: 2, Body: "question", State: "received"},
	}
	view.ReplyPending = true
	render := func(known string) (*httptest.ResponseRecorder, workspaceDelta) {
		t.Helper()
		rec := httptest.NewRecorder()
		writeWorkspaceDelta(rec, view, known)
		var delta workspaceDelta
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &delta); err != nil {
				t.Fatal(err)
			}
		}
		return rec, delta
	}
	full, initial := render("")
	if full.Code != http.StatusOK || initial.View == nil || initial.Runtime == nil || len(initial.Changed) != 2 {
		t.Fatalf("initial snapshot code=%d: %+v", full.Code, initial)
	}
	same, _ := render(initial.Revision)
	if same.Code != http.StatusNoContent || same.Body.Len() != 0 {
		t.Fatalf("unchanged snapshot: code=%d bytes=%d", same.Code, same.Body.Len())
	}
	view.Activity = "thinking"
	progress, update := render(initial.Revision)
	if update.View != nil || update.Runtime == nil || update.Runtime.Activity != "thinking" || len(update.Changed) != 0 {
		t.Fatalf("progress resent unchanged data: %+v", update)
	}
	if progress.Body.Len() >= full.Body.Len()/10 {
		t.Fatalf("progress used %d of %d bytes", progress.Body.Len(), full.Body.Len())
	}
	t.Logf("initial=%d bytes, unchanged=0, progress=%d bytes", full.Body.Len(), progress.Body.Len())
	view.ReplyPending = false
	view.Activity = ""
	view.Messages[1].Answer = "done"
	_, complete := render(update.Revision)
	if complete.Runtime == nil || complete.Runtime.ReplyPending || complete.Runtime.Activity != "" ||
		len(complete.Changed) != 1 || complete.Changed[1].Answer != "done" {
		t.Fatalf("completion delta: %+v", complete)
	}
	view.Messages = append(view.Messages[1:], mindfs.WorkspaceExchange{ID: "new", Sequence: 3})
	_, moved := render(complete.Revision)
	if len(moved.Changed) != 1 || moved.Changed[1].ID != "new" {
		t.Fatalf("new row resent a moved row: %+v", moved)
	}
	view.Messages = append(view.Messages, mindfs.WorkspaceExchange{ID: "feedback", Kind: "delivery", Sequence: 4, State: "processed", Answer: "完成并归档"})
	_, delivery := render(moved.Revision)
	if len(delivery.Changed) != 1 || delivery.Changed[2].Kind != "delivery" || delivery.Changed[2].Body != "" || delivery.Changed[2].Answer != "完成并归档" || delivery.Runtime != nil {
		t.Fatalf("delivery appeared as input or changed runtime: %+v", delivery)
	}
	if again, _ := render(delivery.Revision); again.Code != http.StatusNoContent {
		t.Fatalf("duplicate delivery: %s", again.Body.String())
	}
}
