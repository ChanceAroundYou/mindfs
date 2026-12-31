package mindfs

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPeerDocumentUnknownReceiptDoesNotReplay(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	f.svc.WriterGate = NewWriterGate()
	file := filepath.Join(f.store.root.RootPath, "peer.md")
	must(t, os.WriteFile(file, []byte("before more"), 0600), "document")
	d := ProjectPeerDocument{Path: "peer.md", Version: projectPayloadHash("before more"), Old: "before", New: "after"}
	check := func(context.Context) error { return nil }
	request := "peer:" + hex.EncodeToString(make([]byte, 32))
	receipt, err := f.svc.ApplyPeerDocument(t.Context(), f.ref, request, d, check, check)
	if err != nil || !strings.Contains(receipt, `"state":"verified"`) {
		t.Fatalf("first: %s %v", receipt, err)
	}
	unknown := strings.Replace(receipt, `"state":"verified"`, `"state":"execution_unknown"`, 1)
	_, err = f.store.db.Exec(`UPDATE project_target_receipts SET receipt_json=? WHERE kind=?`, unknown, projectDocumentTool)
	must(t, err, "set unknown receipt")
	must(t, os.WriteFile(file, []byte("external change"), 0600), "external edit")
	got, err := f.svc.ApplyPeerDocument(t.Context(), f.ref, request, d, check, check)
	if err != nil || got != unknown {
		t.Fatalf("unknown: %s %v", got, err)
	}
	read, err := f.svc.ReadPeerDocumentReceipt(t.Context(), f.ref, request, d.Path, check)
	if err != nil || read != unknown {
		t.Fatalf("receipt read: %s %v", read, err)
	}
	if _, err := f.svc.ReadPeerDocumentReceipt(t.Context(), f.ref, request, "other.md", check); err == nil {
		t.Fatal("receipt matched a different path")
	}
	if _, err := f.svc.ReadPeerDocumentReceipt(t.Context(), f.ref, "peer:"+strings.Repeat("f", 64), d.Path, check); err == nil {
		t.Fatal("receipt matched a different request")
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "external change" {
		t.Fatalf("replayed: %s %v", data, err)
	}
}
