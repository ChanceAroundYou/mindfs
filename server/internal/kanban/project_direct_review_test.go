package kanban

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectDirectCloseoutWithoutRun(t *testing.T) {
	for _, mode := range []string{"pass", "auto", "reply_auto", "reply", "reply_not_read", "not_read", "changed", "new_message", "new_run"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := &lcCloseoutFixture{}
			f.lcDialogActionFixture = newLCDialogActionFixture(t, "proj_direct", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				if !req.ReadOnly {
					return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, f.next(ctx, req)
				}
				if strings.HasPrefix(mode, "reply") {
					if len(req.Tools) != 2 || req.Tools[1].Name != "router_read_nonfile_delivery" || !strings.Contains(req.Prompt, "deliver analysis") {
						return RouterAgentResult{}, ErrProjectActionSubmitInvalid
					}
					i := strings.Index(req.Prompt, projectNonfilePrefix)
					if i < 0 {
						return RouterAgentResult{}, ErrProjectActionSubmitInvalid
					}
					ref, _, _ := strings.Cut(req.Prompt[i:], "\"")
					if mode == "reply" || mode == "reply_auto" {
						args, _ := json.Marshal(map[string]string{"evidence_ref": ref})
						out, err := req.Tools[1].Handler(ctx, args)
						if err != nil || !strings.Contains(out, "written") {
							t.Errorf("read reply: %v %s", err, out)
						}
					}
					return RouterAgentResult{SessionKey: req.SessionKey, FinalText: `{"verdict":"pass","findings":["matched reply"],"missing":[]}`}, nil
				}
				if len(req.Tools) != 1 || req.Tools[0].Name != "router_read_file" || !strings.Contains(req.Prompt, "deliver analysis") || !strings.Contains(req.Prompt, "analysis.txt") {
					t.Errorf("missing reviewer scope")
					return RouterAgentResult{}, ErrProjectActionSubmitInvalid
				}
				if !strings.HasSuffix(mode, "not_read") {
					if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"analysis.txt"}`)); err != nil {
						return RouterAgentResult{}, err
					}
				}
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: `{"verdict":"pass","findings":["analysis.txt contains requested output"],"missing":[]}`}, nil
			})
			f.switchTaskToProject(t, "task-a")
			p := f.registerPilot(t, "task-a", 2)
			user := func() string { return p.ActorID }
			f.life = NewPendingAskApprovalLifecycle(f.svc, user)
			f.svc.SetApprovalCreator(f.life)
			f.svc.SetApprovalUserProvider(user)
			f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
			id := f.tasks["task-a"]
			file := filepath.Join(f.store.root.RootPath, "analysis.txt")
			must(t, os.WriteFile(file, []byte("analysis result"), 0600), "file")
			review := map[string]any{"direct_files": []string{"analysis.txt"}, "reviewer": RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}}
			if strings.HasPrefix(mode, "reply") {
				delete(review, "direct_files")
				review["direct_reply"] = true
			}
			f.request(t, "review", review, false)
			acts := NewActivityStore(f.store.db)
			add := func(a TaskActivity) { a.TaskID = id; a.RootID = f.rootID; must(t, acts.Insert(ctx, &a), "activity") }
			add(TaskActivity{ID: "user-a", Type: ActivityTypeUserMessage, Body: "deliver analysis"})
			add(TaskActivity{ID: "reply-a", Type: ActivityTypeAgentReply, Body: "written", Status: ActivityStatusCompleted, ReplyToID: "user-a"})
			if hint := projectCloseoutHint(ctx, f.store, id); !strings.Contains(hint, "direct_conversation") {
				t.Fatalf("hint: %q", hint)
			}
			f.request(t, "record_acceptance", lcEvidence("analysis.txt"), false)
			f.approve(t, f.request(t, "review", review, true))
			deadline := time.Now().Add(5 * time.Second)
			for {
				v, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, "")
				must(t, err, "review")
				if v.Status != "running" {
					if (v.Status == "passed") != (!strings.HasSuffix(mode, "not_read")) {
						t.Fatalf("review status %s: %s", v.Status, v.Error)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("review timeout")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if strings.HasSuffix(mode, "not_read") {
				f.request(t, "record_acceptance", lcEvidence("analysis.txt"), false)
				return
			}
			f.request(t, "record_acceptance", lcEvidence("another.txt"), false)
			items := lcEvidence("analysis.txt")
			if mode == "reply" || mode == "reply_auto" {
				v, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, "")
				must(t, err, "direct review")
				items = map[string]any{"items": []AcceptanceItemInput{{Text: "analysis", EvidenceClass: AcceptanceIndependentVerification, EvidenceRef: projectDirectReplyRef(v.Baseline.DirectDigest)}}}
			}
			if !strings.Contains(mode, "auto") {
				f.approve(t, f.request(t, "record_acceptance", items, true))
			}
			ask := f.request(t, "complete_task", map[string]any{"summary": "verified"}, true)
			switch mode {
			case "changed":
				must(t, os.WriteFile(file, []byte("changed"), 0600), "file changed")
			case "new_message":
				add(TaskActivity{ID: "user-b", Type: ActivityTypeUserMessage, Body: "one more request"})
			case "new_run":
				must(t, f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "superseding-run", TaskID: id, Graph: wfDef(wfNode("work", NodeKindAgent))}), "new run")
			default:
				f.approve(t, ask)
				task, err := f.store.GetTask(ctx, id)
				if err != nil || task.Status != StatusSuccess {
					t.Fatalf("task=%+v %v", task, err)
				}
				if run, found, err := f.svc.runflowForTask(ctx, f.store, id); run != nil || found || err != nil {
					t.Fatal("fabricated run")
				}
				f.approve(t, f.request(t, "archive_task", nil, true))
				return
			}
			claimed := claimResume(t, f.life, ask)
			if _, err := f.svc.ResumeApprovedProjectAction(ctx, claimed); err == nil {
				t.Fatal("accepted stale approval")
			}
			task, err := f.store.GetTask(ctx, id)
			if err != nil || task.Status == StatusSuccess {
				t.Fatal("stale approval completed task")
			}
		})
	}
}
