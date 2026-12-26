package kanban

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type codexVerifierAgent struct {
	verifierAgent
	testTurn func(RouterAgentRequest) string
}

func (a *codexVerifierAgent) RunRouterTurn(_ context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.calls++
	return RouterAgentResult{SessionKey: req.SessionKey, FinalText: a.testTurn(req)}, nil
}

func codexVerificationFixture(t *testing.T) (*completionFixture, TaskCompletion, *codexVerifierAgent) {
	t.Helper()
	f := newCompletionFixture(t, acceptanceContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{"outcome": "done"}, "")
	recordAcceptance(t, f, AcceptanceItemInput{Text: "README.md 已写入说明", EvidenceClass: AcceptanceIndependentVerification})
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeCoordinate, Agent: "codex", Model: "gpt-6.3-astra"})
	agent := &codexVerifierAgent{}
	f.svc.SetRouterAgent(agent)
	decision := insertVerifierDecision(t, f, "decision-codex", "README.md 已写入说明")
	report := f.evaluate(t)
	row := TaskCompletion{TaskID: f.task.ID, RunID: f.run.ID, DecisionID: decision.ID, Status: CompletionStatusVerifying,
		VerifierKey: completionVerifierKey(f.task.ID, f.run.ID, completionGapHash(report)), ReportJSON: completionReportJSON(report)}
	must(t, f.store.UpsertTaskCompletion(t.Context(), row), "verifying")
	return f, completionRecord(t, f), agent
}

const codexPass = `{"verdict":"pass","findings":["README.md 里有新说明"],"missing":[]}`
const codexRead = `{"path":"README.md"}`

func TestCodexVerifierRequiresCurrentEvidence(t *testing.T) {
	for _, tc := range []string{"pass", "no_read", "no_content", "uncertain", "empty_findings", "changed_content", "task_cancelled", "rebound", "new_decision", "replaced_directory", "hard_gap"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			f, row, agent := codexVerificationFixture(t)
			workspace := filepath.Join(t.TempDir(), "worktree")
			must(t, os.Mkdir(workspace, 0700), "mkdir")
			must(t, f.store.setWorktreeRefs(ctx, f.task.ID, f.root.ID, workspace, true), "bind")
			must(t, os.WriteFile(filepath.Join(f.root.RootPath, "README.md"), []byte("other"), 0600), "main file")
			file := filepath.Join(workspace, "README.md")
			content := "新说明"
			if tc == "no_content" {
				content = ""
			}
			must(t, os.WriteFile(file, []byte(content), 0600), "proof")
			var late RouterToolSpec
			agent.testTurn = func(req RouterAgentRequest) string {
				if req.Agent != "codex" || req.Model != "gpt-6.3-astra" || !req.ReadOnly || req.Cwd != "" || req.SessionKey != row.VerifierKey ||
					!req.ToolPolicy.DenyByDefault || len(req.Tools) != 1 || req.Tools[0].Name != "router_read_file" ||
					req.Tools[0].Class != RouterToolRead || req.Tools[0].Mutability != RouterToolReadOnly || !strings.Contains(req.DeveloperInstructions, "router_read_file") {
					t.Fatalf("bad verification scope: %+v", req)
				}
				late = req.Tools[0]
				for _, bad := range []string{`{"path":".env"}`, `{"path":"../README.md"}`, `{"path":"README.md","write":true}`} {
					if _, err := late.Handler(ctx, json.RawMessage(bad)); err == nil {
						t.Fatalf("accepted %s", bad)
					}
				}
				if tc == "no_read" {
					return codexPass
				}
				text, err := late.Handler(ctx, json.RawMessage(codexRead))
				if err != nil || !strings.Contains(text, content) || strings.Contains(text, "other") {
					t.Fatalf("read %v, %s", err, text)
				}
				switch tc {
				case "uncertain":
					return `{"verdict":"uncertain","findings":[]}`
				case "empty_findings":
					return `{"verdict":"pass","findings":[]}`
				case "changed_content":
					must(t, os.WriteFile(file, []byte("other"), 0600), "replace proof")
				case "task_cancelled":
					must(t, f.store.UpdateTaskStatus(ctx, f.task.ID, StatusCancelled, false), "cancel")
				case "rebound":
					must(t, f.store.ClearWorktreeRefs(ctx, f.task.ID), "clear tree")
				case "new_decision":
					row.DecisionID = "next"
					must(t, f.store.UpsertTaskCompletion(ctx, row), "new generation")
				case "replaced_directory":
					must(t, os.Rename(workspace, workspace+"-old"), "move tree")
					must(t, os.Mkdir(workspace, 0700), "new tree")
					must(t, os.WriteFile(file, []byte(content), 0600), "new proof")
				case "hard_gap":
					f.addAttempt(t, "build", RunflowNodeFail, nil, "")
				}
				if tc == "rebound" || tc == "new_decision" || tc == "task_cancelled" || tc == "replaced_directory" {
					if _, err := late.Handler(ctx, json.RawMessage(codexRead)); err == nil {
						t.Fatal("stale handler still reads")
					}
				}
				return codexPass
			}
			must(t, f.svc.verifyStoredCompletion(ctx, f.store, f.task.ID, f.run.ID, row.DecisionID, f.svc.RouterConfig()), "verify")
			if agent.calls != 1 {
				t.Fatalf("got %d turns, want one", agent.calls)
			}
			if _, err := late.Handler(ctx, json.RawMessage(codexRead)); err == nil {
				t.Fatal("handler survived turn")
			}
			got := completionRecord(t, f)
			task, err := f.store.GetTask(ctx, f.task.ID)
			must(t, err, "task")
			if tc == "new_decision" {
				if got.DecisionID != "next" || got.Status != CompletionStatusVerifying {
					t.Fatalf("overwrote successor %+v", got)
				}
				return
			}
			if tc == "task_cancelled" && task.Status != StatusCancelled {
				t.Fatal("resurrected task")
			}
			if tc == "pass" {
				if task.Status != StatusSuccess || got.Status != CompletionStatusCompleted || got.VerifierVerdict != CompletionVerdictPass {
					t.Fatalf("pass not settled %+v", got)
				}
			} else if task.Status == StatusSuccess || got.Status != CompletionStatusBlocked || got.VerifierVerdict == CompletionVerdictPass {
				t.Fatalf("invalid evidence accepted: %+v", got)
			}
		})
	}
}

func TestCodexVerifierRejectsMissingBinding(t *testing.T) {
	for _, tc := range []string{"wrong_key", "wrong_run", "blocked", "removed", "unbound"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			f, row, agent := codexVerificationFixture(t)
			agent.testTurn = func(RouterAgentRequest) string { t.Fatal("started verifier on stale binding"); return "" }
			switch tc {
			case "wrong_key":
				row.VerifierKey = "wrong"
			case "wrong_run":
				row.RunID = "other"
			case "blocked":
				row.Status = CompletionStatusBlocked
			case "removed", "unbound":
				must(t, f.store.setWorktreeRefs(ctx, f.task.ID, f.root.ID, filepath.Join(t.TempDir(), "gone"), true), "removed")
				if tc == "unbound" {
					must(t, f.store.ClearWorktreeRefs(ctx, f.task.ID), "clear")
				}
			}
			must(t, f.store.UpsertTaskCompletion(ctx, row), "seed")
			must(t, f.svc.verifyStoredCompletion(ctx, f.store, f.task.ID, f.run.ID, row.DecisionID, f.svc.RouterConfig()), "verify")
			got := completionRecord(t, f)
			if got.VerifierKey != row.VerifierKey || got.RunID != row.RunID || got.Status == CompletionStatusCompleted {
				t.Fatalf("changed binding %+v", got)
			}
		})
	}
}
