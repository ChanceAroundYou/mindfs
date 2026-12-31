//go:build linux

package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectDocumentEditThroughBoundTool(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	root := f.store.root.RootPath
	source := &ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: f.svc.ApprovalUser(), RootPath: root, RootInstance: f.ref.RootInstance, ProjectID: f.ref.ProjectID, Capability: lcVerifiedReadCap(), DecisionVersion: 1, MandateGeneration: 1}}
	f.svc.SetProjectDialogReadGrantSource(source)
	f.svc.WriterGate = NewWriterGate()
	file := filepath.Join(root, "note.md")
	must(t, os.WriteFile(file, []byte("before"), 0600), "sample")
	must(t, os.Chmod(file, 0664), "initial mode")
	must(t, os.MkdirAll(filepath.Join(root, "sub", ".git"), 0700), "nested checkout")
	must(t, os.WriteFile(filepath.Join(root, "sub", "note.md"), []byte("before"), 0600), "nested document")
	must(t, os.Symlink(file, filepath.Join(root, "alias.md")), "symlink")
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		edit, read := tools[projectDocumentTool].Handler, tools["router_read_file"].Handler
		if edit == nil || read == nil {
			return errors.New("missing owner tools")
		}
		raw, err := read(ctx, []byte(`{"path":"note.md"}`))
		var observed struct{ Version string }
		if err != nil || json.Unmarshal([]byte(raw), &observed) != nil || observed.Version != projectPayloadHash("before") {
			return fmt.Errorf("initial read %s %v", raw, err)
		}
		change := documentChange{"note.md", observed.Version, "before", "after"}
		call := func(c documentChange) (string, error) { args, _ := json.Marshal(c); return edit(ctx, args) }
		for _, name := range []string{"sub/note.md", "../note.md", ".mindfs/note.md", "AGENTS.md", "SKILL.md", "alias.md", "absent.md", "note.sh"} {
			bad := change
			bad.Path = name
			if _, err := call(bad); err == nil {
				return fmt.Errorf("allowed %s", name)
			}
		}
		release, err := f.svc.AcquireNodeWriter(ctx, root, "")
		if err != nil {
			return err
		}
		_, err = call(change)
		release()
		if err == nil {
			return errors.New("overlapping writer accepted")
		}
		receipt, err := call(change)
		if err != nil || !strings.Contains(receipt, `"state":"verified"`) {
			return fmt.Errorf("write %v %s", err, receipt)
		}
		replay, err := call(change)
		if err != nil || replay != receipt {
			return fmt.Errorf("replay %v %s", err, replay)
		}
		change.New = "other"
		if _, err = call(change); !errors.Is(err, ErrProjectActionSubmitConflict) {
			return fmt.Errorf("stale edit %v", err)
		}
		source.allowed = false
		change.Version, change.Old = projectPayloadHash("after"), "after"
		if _, err := call(change); err == nil {
			return errors.New("edit after revoke")
		}
		return nil
	}
	msg, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", Body: "修改 note.md", ClientMessageID: "doc-edit"})
	must(t, err, "post")
	f.serveProjectDialog(t, msg)
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0664 {
		t.Fatalf("original file mode not preserved %v %v", st, err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "after" {
		t.Fatalf("document %q %v", data, err)
	}
	var n int
	must(t, f.store.db.QueryRow("SELECT count(*) FROM project_target_receipts WHERE kind=?", projectDocumentTool).Scan(&n), "audit")
	if n != 1 {
		t.Fatalf("%d writes", n)
	}
}

func TestProjectDocumentStopAtPublish(t *testing.T) {
	for _, stop := range []string{"inbox", "action", "global"} {
		t.Run(stop, func(t *testing.T) {
			f := forceCloseFixture(t, "task-a")
			f.next = func(ctx context.Context, req RouterAgentRequest) error {
				turn, _ := ProjectContextTurnFromContext(ctx)
				b := projectDialogMainBinding(turn)
				id := "document:test"
				_, err := f.store.db.ExecContext(ctx, `INSERT INTO project_target_receipts
 (request_id,project_id,node_id,root_id,root_instance,revision,kind,payload_hash,payload_json,receipt_json,applied_at)
 VALUES(?,?,?,?,?,?,?,'hash','{}','{}','now')`, id, b.ProjectID, b.NodeID, b.RootID, b.RootInstance, b.Revision, projectDocumentTool)
				if err != nil {
					return err
				}
				calls := 0
				publish := func() error { calls++; return nil }
				if err := publishProjectDocument(ctx, f.store, turn, id, publish); err != nil {
					return err
				}
				if stop == "action" || stop == "global" {
					_, err = NewProjectOwnership(f.store, b.NodeID, nil).RequestProjectStop(ctx, b.Ref, ProjectStopRequest{RequestID: "stop", ActionID: id, TargetNodeID: b.NodeID, TargetRootID: b.RootID, Reachable: true})
					if stop == "global" && err == nil {
						_, err = f.store.db.ExecContext(ctx, "UPDATE project_stops SET action_id='' WHERE request_id='stop'")
					}
				} else {
					_, err = f.store.db.ExecContext(ctx, "UPDATE project_inbox_messages SET state='revoked' WHERE request_id=?", turn.TurnID)
				}
				if err != nil {
					return err
				}
				got := publishProjectDocument(ctx, f.store, turn, id, publish)
				if got == nil || calls != 1 {
					return fmt.Errorf("stop ignored %d %v", calls, got)
				}
				if stop == "inbox" {
					_, err = f.store.db.ExecContext(ctx, "UPDATE project_inbox_messages SET state='consumed' WHERE request_id=?", turn.TurnID)
				}
				return err
			}
			f.postAndServe(t, "stop-race", "停止检查")
		})
	}
}

func TestOwnerCreateDocumentAndVerify(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	root := f.store.root.RootPath
	source := &ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: f.svc.ApprovalUser(), RootPath: root, RootInstance: f.ref.RootInstance, ProjectID: f.ref.ProjectID, Capability: lcVerifiedReadCap(), DecisionVersion: 1, MandateGeneration: 1}}
	f.svc.SetProjectDialogReadGrantSource(source)
	f.svc.WriterGate = NewWriterGate()
	must(t, os.MkdirAll(filepath.Join(root, "nested", ".git"), 0700), "nested")
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		edit := tools[projectDocumentTool].Handler
		if edit == nil {
			return errors.New("missing edit tool")
		}
		create := func(name, text string) (string, error) {
			raw, _ := json.Marshal(documentChange{Path: name, Version: "absent", New: text})
			return edit(ctx, raw)
		}
		for _, name := range []string{"AGENTS.md", "note.sh", "nested/note.md", "../x.md", ".mindfs/note.txt", "missing/new.md"} {
			if _, err := create(name, "body"); err == nil {
				return fmt.Errorf("accepted %s", name)
			}
		}
		receipt, err := create("report.md", "first version\n")
		if err != nil || !strings.Contains(receipt, `"state":"verified"`) {
			return fmt.Errorf("create: %s %v", receipt, err)
		}
		var result map[string]string
		if err := json.Unmarshal([]byte(receipt), &result); err != nil {
			return err
		}
		id := result["request_id"]
		inspect := tools["project_inspect"].Handler
		args, _ := json.Marshal(map[string]string{"view": "document_receipt", "request_id": id})
		if got, err := inspect(ctx, args); err != nil || got != receipt {
			return fmt.Errorf("receipt %s %v", got, err)
		}
		if _, err := localDocumentReceipt(ctx, f.store, f.ref, "other-account", id); err == nil {
			return errors.New("wrong actor receipt")
		}
		replay, err := create("report.md", "first version\n")
		if err != nil || replay != receipt {
			return fmt.Errorf("replay: %s %v", replay, err)
		}
		if _, err := create("report.md", "overwrite"); !errors.Is(err, ErrProjectActionSubmitConflict) {
			return fmt.Errorf("overwrite: %v", err)
		}
		if os.Getenv("MINDFS_TEST_ISOLATED_CHECKS") == "1" {
			raw, err := tools["router_readonly_shell"].Handler(ctx, []byte(`{"argv":["git","diff","--check","report.md"]}`))
			if err != nil || !strings.Contains(raw, `"result":"clean"`) || !strings.Contains(raw, projectPayloadHash("first version\n")) {
				return fmt.Errorf("isolated check: %s %v", raw, err)
			}
		}
		return nil
	}
	msg, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", Body: "直接新建 report.md 并核对", ClientMessageID: "create-doc"})
	must(t, err, "post")
	f.serveProjectDialog(t, msg)
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			for _, id := range []string{msg.ID, "nonsense"} {
				args, _ := json.Marshal(map[string]string{"view": "document_receipt", "message_id": id, "path": "report.md"})
				out, err := tool.Handler(ctx, args)
				if id == msg.ID {
					if err != nil || !strings.Contains(out, `"state":"verified"`) || !strings.Contains(out, `"truncated":false`) {
						return fmt.Errorf("missing receipt by message: %s %v", out, err)
					}
				} else if err == nil {
					return errors.New("unrelated message returned receipt")
				}
			}
			return nil
		}
		return errors.New("no inspect")
	}
	f.postAndServe(t, "doc-recovery", "核对写入结果")
	data, err := os.ReadFile(filepath.Join(root, "report.md"))
	if err != nil || string(data) != "first version\n" {
		t.Fatalf("document %q %v", data, err)
	}
}

func TestPeerDocumentCreateDoesNotClobber(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	f.svc.WriterGate = NewWriterGate()
	d := ProjectPeerDocument{Path: "peer.md", Version: "absent", New: "initial"}
	check := func(context.Context) error { return nil }
	receipt, err := f.svc.ApplyPeerDocument(t.Context(), f.ref, "create", d, check, check)
	if err != nil || !strings.Contains(receipt, `"state":"verified"`) {
		t.Fatalf("first: %s %v", receipt, err)
	}
	d.New = "different"
	if _, err := f.svc.ApplyPeerDocument(t.Context(), f.ref, "different", d, check, check); !errors.Is(err, ErrProjectActionSubmitConflict) {
		t.Fatalf("overwrite: %v", err)
	}
}

func TestProjectDocumentReceiptPages(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	const message = "pmsg_test"
	for i := range 21 {
		payload, _ := jsonMarshal(map[string]string{"actor": "local", "turn": projectDialogInboxRequestID(message), "path": "test.md", "before": fmt.Sprint(i)})
		hash := projectPayloadHash(payload)
		id := "document:" + projectPayloadHash(f.ref.ProjectID+"\x00"+f.ref.RootInstance+"\x00"+hash)
		receipt, _ := jsonMarshal(map[string]string{"request_id": id, "path": "test.md", "before": fmt.Sprint(i), "state": "verified"})
		_, err := f.store.db.Exec(`INSERT INTO project_target_receipts(request_id,project_id,node_id,root_id,root_instance,revision,kind,payload_hash,payload_json,receipt_json,applied_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, f.ref.ProjectID, f.ref.NodeID, f.ref.RootID, f.ref.RootInstance, f.ref.Revision, projectDocumentTool, hash, payload, receipt, "same-time")
		must(t, err, "fixture")
	}
	seen := map[string]bool{}
	for _, offset := range []int{0, 20} {
		out, err := localDocumentReceiptsForMessage(t.Context(), f.store, f.ref, "local", message, "test.md", offset)
		must(t, err, "read")
		var page struct {
			Items []map[string]string `json:"items"`
			Next  int                 `json:"next_offset"`
			More  bool                `json:"truncated"`
		}
		must(t, json.Unmarshal([]byte(out), &page), "page")
		if page.More != (offset == 0) || page.Next != 20-offset {
			t.Fatalf("invalid page %s", out)
		}
		for _, r := range page.Items {
			seen[r["request_id"]] = true
		}
	}
	if len(seen) != 21 {
		t.Fatalf("found %d receipts", len(seen))
	}
}
