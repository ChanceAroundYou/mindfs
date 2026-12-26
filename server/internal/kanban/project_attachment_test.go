package kanban

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectAttachments(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_media", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	cap := lcVerifiedReadCap()
	cap.Adapter = "codex"
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	dir := filepath.Join(root.SharedMetaDir(), "upload", "2026-12-27")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "报告 (1).txt"), filepath.Join(root.RootPath, "report.txt")} {
		if err = os.WriteFile(path, []byte("user evidence sk-1234567890abcdefghij"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	input := ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "first", Body: "read\n[file: .mindfs/upload/2026-12-27/报告 (1).txt]\n[file: .mindfs/upload/2026-12-27/.env]\n[file: .mindfs/upload/2026-12-27/../private.txt]\n[file: .mindfs/tasks.db]"}
	ctx := t.Context()
	first, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil || len(first.Attachments) != 1 || first.Attachments[0].Name != "报告 (1).txt" {
		t.Fatalf("%+v: %v", first.Attachments, err)
	}
	input.ClientMessageID = "stopped"
	stopped, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.svc.StopProjectDialog(ctx, f.binds["main"], stopped.ID); err != nil {
		t.Fatal(err)
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tools := map[string]RouterToolSpec{}
		for _, spec := range req.Tools {
			tools[spec.Name] = spec
		}
		check := func(name, args, want string) {
			t.Helper()
			if tools[name].Handler == nil {
				t.Fatal("not bound", name)
			}
			result, err := tools[name].Handler(ctx, []byte(args))
			if want == "" && err == nil || want != "" && (err != nil || !strings.Contains(result, want)) || strings.Contains(result, "1234567890abcdefghij") {
				t.Fatalf("%s %s: %s %v", name, args, result, err)
			}
		}
		check("router_list_attachments", "{}", first.ID)
		check("router_read_attachment", fmt.Sprintf(`{"message_id":%q,"order":1}`, stopped.ID), "")
		if tools["router_browser_inspect"].Handler == nil {
			t.Fatal("missing browser tool")
		}
		if required, _ := tools["router_browser_inspect"].InputSchema["required"].([]string); len(required) != 0 {
			t.Fatal("path and order are alternative selectors")
		}
		check("router_read_attachment", fmt.Sprintf(`{"message_id":%q,"order":1}`, first.ID), "user evidence")
		check("router_read_attachment", `{"message_id":"foreign","order":1}`, "")
		check("router_read_attachment", `{"path":".mindfs/upload/2026-12-27/报告 (1).txt","order":1}`, "")
		check("router_view_image", `{"order":1}`, "")
		check("router_read_resource", `{"path":"report.txt"}`, "user evidence")
		check("router_read_resource", `{"path":".mindfs/tasks.db"}`, "")
		check("router_read_resource", `{"task_id":"foreign","path":"report.txt"}`, "")
		if strings.Contains(req.Prompt, "read again") {
			check("router_read_attachment", `{"order":1}`, "")
			f.svc.SetProjectDialogReadGrant(nil)
			check("router_list_attachments", "{}", "")
		} else {
			check("router_read_attachment", `{"order":1}`, "user evidence")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, first, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	input.ClientMessageID = "second"
	input.Body = "read again"
	second, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, second, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestProjectInspectPilotExpiry(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_check_pilot", nil)
	state := f.switchTaskToProject(t, "task-a")
	pilot := f.registerPilot(t, "task-a", state.Generation)
	turn := &ProjectContextTurn{holder: f.rs, RootID: f.rootID, ProjectID: f.ref.ProjectID, Ref: f.ref}
	target := &routerReadTarget{auth: RouterReadAuthorization{ExpiresAt: time.Now().Add(15 * time.Minute)}}
	got, err := projectPreflight(t.Context(), turn, target, "", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"pilot_task":"` + pilot.TaskID + `"`, `"generation":2`, `"owner":"project"`, `"read_expires_at"`, `"pilot_expires_at"`, `"eligible":true`, `"unresolved_claims":0`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s: %s", want, got)
		}
	}
}
