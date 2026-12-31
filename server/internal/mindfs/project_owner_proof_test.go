package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// loopDelivery isolates execution and independent review, but leaves the actual
// dispatch, settlement, review bookkeeping and approval to the production path.
type loopDelivery struct {
	t                           *testing.T
	f                           *lcDialogActionFixture
	binary, modelRoot, dir      string
	mu                          sync.Mutex
	executions                  []WorkflowNodeExecution
	versions, sessions, reviews []string
	first                       string
	missing                     []string
}

func newLoopDelivery(t *testing.T, f *lcDialogActionFixture, modelBinary string) *loopDelivery {
	t.Helper()
	tieredGitDocs(t, f.store.root.RootPath)
	d := &loopDelivery{t: t, f: f, binary: modelBinary, modelRoot: t.TempDir(), dir: f.store.root.RootPath}
	f.svc.SetWorkflowNodeRunner(d)
	return d
}
func (d *loopDelivery) EnsureWorkflowNodeSession(_ context.Context, _ WorkflowNodeExecution) (string, error) {
	return "loop-delivery-worker", nil
}
func (d *loopDelivery) model(ctx context.Context, policy, input string) (string, error) {
	return runOwnerModel(d.t, ctx, d.modelRoot, d.binary, "gpt-6-luna", policy, input)
}
func (d *loopDelivery) git(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", d.dir}, args...)...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}
func (d *loopDelivery) RunWorkflowNode(ctx context.Context, e WorkflowNodeExecution) (WorkflowNodeResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e.RuntimeRootPath != d.dir {
		return WorkflowNodeResult{}, fmt.Errorf("wrong execution root %q", e.RuntimeRootPath)
	}
	if len(d.executions) >= 2 {
		return WorkflowNodeResult{}, fmt.Errorf("unexpected extra execution")
	}
	first := len(d.executions) == 0
	var content string
	if first {
		if !strings.Contains(e.Prompt, "17") || !strings.Contains(e.Prompt, "23") {
			return WorkflowNodeResult{}, fmt.Errorf("original request absent: %s", e.Prompt)
		}
		content = "17 × 23 = 391\n"
		if d.binary != "" {
			var err error
			content, err = d.model(ctx, "你是执行者。只写一行完整乘法等式（因数、乘号、等号、结果），暂不附额外验算凭据。不要用工具。\n", e.Prompt)
			if err != nil {
				return WorkflowNodeResult{}, err
			}
			content = strings.TrimSpace(content) + "\n"
		}
		if !strings.Contains(content, "391") || strings.Contains(content, "340") {
			return WorkflowNodeResult{}, fmt.Errorf("invalid initial delivery %q", content)
		}
		d.first = content
	} else {
		matched := false
		for _, gap := range d.missing {
			if strings.Contains(e.Prompt, gap) {
				matched = true
			}
		}
		if !matched {
			return WorkflowNodeResult{}, fmt.Errorf("repair request lacks evidence gap: %s", e.Prompt)
		}
		prior, err := os.ReadFile(filepath.Join(d.dir, "notes.md"))
		if err != nil {
			return WorkflowNodeResult{}, err
		}
		if string(prior) != d.first {
			return WorkflowNodeResult{}, fmt.Errorf("initial artifact changed before repair")
		}
		addition := "核验：17 × (20 + 3) = 340 + 51 = 391\n"
		if d.binary != "" {
			addition, err = d.model(ctx, "你是执行者。针对补证要求，给出一行能独立核验原结果的分配律展开算式，不改原结论。不要使用工具。\n", e.Prompt+"\n原文："+string(prior))
			if err != nil {
				return WorkflowNodeResult{}, err
			}
			addition = strings.TrimSpace(addition) + "\n"
		}
		content = string(prior) + addition
	}
	if err := os.WriteFile(filepath.Join(d.dir, "notes.md"), []byte(content), 0600); err != nil {
		return WorkflowNodeResult{}, err
	}
	if _, err := d.git(ctx, "add", "notes.md"); err != nil {
		return WorkflowNodeResult{}, err
	}
	if _, err := d.git(ctx, "commit", "-m", "deliver notes"); err != nil {
		return WorkflowNodeResult{}, err
	}
	head, err := d.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return WorkflowNodeResult{}, err
	}
	d.executions = append(d.executions, e)
	d.versions = append(d.versions, head)
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, SessionKey: "loop-delivery-worker", Output: map[string]any{"summary": "notes.md 已提交", "artifact": "notes.md"}}, nil
}

func (d *loopDelivery) review(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	result := RouterAgentResult{SessionKey: req.SessionKey}
	if !req.ReadOnly || req.SessionKey == "" {
		return result, fmt.Errorf("review lacks isolated readonly session")
	}
	var read *RouterToolSpec
	for i := range req.Tools {
		if req.Tools[i].Name == "router_read_file" {
			read = &req.Tools[i]
			break
		}
	}
	if read == nil {
		return result, fmt.Errorf("review file tool unavailable")
	}
	raw, err := read.Handler(ctx, json.RawMessage(`{"path":"notes.md"}`))
	if err != nil {
		return result, err
	}
	var file struct {
		Content    string `json:"content"`
		NextOffset *int   `json:"next_offset"`
		Size       *int   `json:"size"`
		Truncated  bool   `json:"truncated"`
		Redacted   bool   `json:"redacted"`
	}
	if err = json.Unmarshal([]byte(raw), &file); err != nil || file.Content == "" || file.NextOffset == nil || file.Size == nil || *file.NextOffset != *file.Size || file.Truncated || file.Redacted {
		return result, fmt.Errorf("incomplete file read: %s %v", raw, err)
	}
	head, err := d.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return result, err
	}
	if d.f != nil && (!strings.Contains(req.Prompt, ownerLoopUserText) || !strings.Contains(req.Prompt, ownerLoopGoal)) {
		return result, fmt.Errorf("review missing original or split instructions: %s", req.Prompt)
	}
	if d.f != nil && (!strings.Contains(req.Prompt, "不能作为本次复核的前置条件") || !strings.Contains(req.Prompt, "核验凭据仍须逐项核对")) {
		return result, fmt.Errorf("independent review must separate downstream owner actions from required evidence")
	}
	var verdict string
	if d.binary != "" {
		verdict, err = d.model(ctx, req.DeveloperInstructions+"\n不要使用工具；以下是 router_read_file 的真实结果。只返回所要求的 JSON。\n", req.Prompt+"\n"+raw)
		if err != nil {
			return result, err
		}
	} else {
		verdict = loopProofVerdict(file.Content)
	}
	var decision struct {
		Verdict string `json:"verdict"`
	}
	_ = json.Unmarshal([]byte(verdict), &decision)
	if d.f != nil {
		d.t.Logf("independent review commit=%s original_and_goal=true bytes=%d verdict=%s", head, len(file.Content), decision.Verdict)
	}
	d.mu.Lock()
	if missing := projectPureEvidenceMissing(verdict); len(missing) > 0 {
		d.missing = missing
	}
	d.sessions = append(d.sessions, req.SessionKey)
	d.reviews = append(d.reviews, head)
	d.mu.Unlock()
	result.FinalText = verdict
	return result, nil
}

func loopProofVerdict(content string) string {
	normalized := strings.NewReplacer(" ", "", "×", "*", "（", "(", "）", ")").Replace(content)
	if !strings.Contains(normalized, "17*23=391") {
		return `{"verdict":"fail","findings":["notes.md 结论不符"],"missing":[],"evidence_missing":[],"defect":null}`
	}
	if !strings.Contains(normalized, "17*(20+3)=340+51=391") {
		if strings.Contains(content, "核验") || strings.Contains(normalized, "17*(20+3)") {
			return `{"verdict":"fail","findings":["notes.md 核验式不符"],"missing":[],"evidence_missing":[],"defect":null}`
		}
		return `{"verdict":"uncertain","findings":[],"missing":[],"evidence_missing":["缺少核验式"],"defect":null}`
	}
	return `{"verdict":"pass","findings":["notes.md 结论为 391，核验式 340 + 51 = 391"],"missing":[],"evidence_missing":[],"defect":null}`
}
func (d *loopDelivery) verify(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.executions) != 2 || len(d.versions) != 2 || d.versions[0] == d.versions[1] || len(d.sessions) != 2 || d.sessions[0] == d.sessions[1] || len(d.reviews) != 2 || d.reviews[0] != d.versions[0] || d.reviews[1] != d.versions[1] {
		t.Fatalf("execution/review mismatch: executions=%d versions=%v sessions=%v reviews=%v", len(d.executions), d.versions, d.sessions, d.reviews)
	}
	a, b := d.executions[0], d.executions[1]
	if a.Task.ID != b.Task.ID || a.RunflowNode.ID != b.RunflowNode.ID || b.RunflowNode.ExecutionGen != a.RunflowNode.ExecutionGen+1 {
		t.Fatalf("wrong task or generation: %+v %+v", a.RunflowNode, b.RunflowNode)
	}
	final, err := os.ReadFile(filepath.Join(d.dir, "notes.md"))
	if err != nil || !strings.HasPrefix(string(final), d.first) || len(final) <= len(d.first) {
		t.Fatalf("initial result not preserved: %q %v", final, err)
	}
}

// Exercise the production review gate with the real file tool, including an
// agent that makes an unsubstantiated pass claim without reading the artifact.
func TestLoopDeliveryReviewEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, content, want string
		noRead              bool
	}{
		{"missing", "17 × 23 = 391\n", "failed", false},
		{"mixed", "17 × 23 = 391\n", "failed", false},
		{"wrong", "17 × 23 = 392\n17 × (20 + 3) = 340 + 51 = 391\n", "failed", false},
		{"incorrect_proof", "17 × 23 = 391\n17 × (20 + 3) = 340 + 51 = 392\n", "failed", false},
		{"valid", "17 × 23 = 391\n17 × (20 + 3) = 340 + 51 = 391\n", "passed", false},
		{"unread_gap", "17 × 23 = 391\n", "failed", true},
		{"unread", "17 × 23 = 391\n17 × (20 + 3) = 340 + 51 = 391\n", "failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newLCCloseout(t)
			dir := f.store.root.RootPath
			tieredGitDocs(t, dir)
			tieredGitCommit(t, dir, "notes.md", tc.content)
			d := &loopDelivery{t: t, dir: dir}
			a := &lcDialogActionAgent{run: func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				if strings.Contains(req.DeveloperInstructions, "在 findings 列出核对到的文件路径") ||
					strings.Contains(req.Prompt, "findings 列") || !strings.Contains(req.DeveloperInstructions, "findings 必须为 []") ||
					!strings.Contains(req.DeveloperInstructions, "混合缺口均不得当作纯缺证") {
					return RouterAgentResult{}, fmt.Errorf("inconsistent evidence instructions: %s / %s", req.DeveloperInstructions, req.Prompt)
				}
				if tc.name == "unread_gap" {
					return RouterAgentResult{SessionKey: req.SessionKey, FinalText: loopProofVerdict(tc.content)}, nil
				}
				if tc.noRead {
					return RouterAgentResult{SessionKey: req.SessionKey, FinalText: `{"verdict":"pass","findings":["notes.md"],"missing":[],"evidence_missing":[]}`}, nil
				}
				result, err := d.review(ctx, req)
				if tc.name == "mixed" {
					// A correct observation plus a gap must not be silently recast as pure missing evidence.
					result.FinalText = `{"verdict":"fail","findings":["notes.md 结论正确"],"missing":["缺少核验式"],"evidence_missing":[],"defect":null}`
				}
				return result, err
			}}
			f.svc.SetRouterAgent(a)
			base, err := CaptureProjectDeliveryBaseline(ctx, dir)
			must(t, err, "baseline")
			id := f.tasks["task-a"]
			must(t, f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, "proof-"+tc.name, RouterSelection{Agent: "codex", Model: "test", Effort: "high"}, base), "start review")
			waitForCondition(t, func() bool {
				r, e := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
				return e == nil && r.Status != "running"
			})
			r, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
			must(t, err, "status")
			var registered int
			must(t, f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_review_evidence_missing WHERE action_id=? AND task_id=? AND run_id=?`, r.ActionID, id, f.runID).Scan(&registered), "registered supplement source")
			if (tc.name == "missing" && registered != 1) || (tc.name != "missing" && registered != 0) {
				t.Fatalf("unexpected supplement sources %d for %s", registered, tc.name)
			}
			if r.Status != tc.want {
				t.Fatalf("status %s: %s", r.Status, r.Error)
			}
		})
	}
}
