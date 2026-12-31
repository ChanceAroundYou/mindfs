package mindfs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPeerDocumentUnknownReceiptDoesNotReplay(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	f.svc.WriterGate = NewWriterGate()
	file := filepath.Join(f.store.root.RootPath, "peer.md")
	must(t, os.WriteFile(file, []byte("before"), 0600), "document")
	d := ProjectPeerDocument{Path: "peer.md", Version: projectPayloadHash("before"), Old: "before", New: "after"}
	check := func(context.Context) error { return nil }
	receipt, err := f.svc.ApplyPeerDocument(t.Context(), f.ref, "original", d, check, check)
	if err != nil || !strings.Contains(receipt, `"state":"verified"`) {
		t.Fatalf("first: %s %v", receipt, err)
	}
	unknown := strings.Replace(receipt, `"state":"verified"`, `"state":"execution_unknown"`, 1)
	_, err = f.store.db.Exec(`UPDATE project_target_receipts SET receipt_json=? WHERE kind=?`, unknown, projectDocumentTool)
	must(t, err, "set unknown receipt")
	must(t, os.WriteFile(file, []byte("external change"), 0600), "external edit")
	got, err := f.svc.ApplyPeerDocument(t.Context(), f.ref, "original", d, check, check)
	if err != nil || got != unknown {
		t.Fatalf("unknown: %s %v", got, err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "external change" {
		t.Fatalf("replayed: %s %v", data, err)
	}
}
