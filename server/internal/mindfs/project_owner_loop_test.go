package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const ownerLoopUserText = "这是新任务，请立即在本项目新建一张普通任务，派一位执行者把17乘23的计算结论交到 notes.md。独立复核结论，验收必须核对同文件另附的验算式，缺少这项凭据不得通过。结论正确但仅缺凭据时在原卡补证。核验通过后完成、归档，并在主对话反馈结果。"

const ownerLoopGoal = "核算 17×23，交付 notes.md 中的计算结论。验收条件：同文件须附可独立复算的验算式作凭据。若仅凭据缺失，请在原卡补证后复核，缺证不得通过。"

type ownerLoopFacts struct {
	Artifact   string          `json:"artifact,omitempty"`
	LastAction string          `json:"last_action,omitempty"`
	Receipt    json.RawMessage `json:"action_receipt,omitempty"`
	Status     string          `json:"card_status,omitempty"`
	NextAction string          `json:"next_action,omitempty"`

	OriginalRequest string   `json:"original_request"`
	TaskID          string   `json:"task_id"`
	TaskSnapshot    string   `json:"task_snapshot"`
	ReviewSnapshot  string   `json:"review_snapshot,omitempty"`
	AvailableTools  []string `json:"available_tools"`
	Archived        bool     `json:"archived"`
}

func TestProjectOwnerLoop(t *testing.T) {
	runProjectOwnerLoop(t, "", deterministicOwnerLoopChoice, false)
}

// This is comparison evidence only: the optional model chooses a text action,
// then runProjectOwnerLoop invokes project tool handlers from its test adapter.
// The real SDK callback and error-output loop is covered in the API package.
func TestProjectOwnerLoopModel(t *testing.T) {
	binary := os.Getenv("MINDFS_TEST_OWNER_CODEX")
	if binary == "" {
		t.Skip("set MINDFS_TEST_OWNER_CODEX to opt into isolated owner decisions")
	}
	root := t.TempDir()
	choose := func(ctx context.Context, facts ownerLoopFacts) (string, error) {
		policy := `你负责完成用户交付。输入是当前卡的真实观察，原任务要求在 original_request。按任务状态、交付结果和复核回执选一个动作，只输出对应英文单词。宿主负责读数据和调用工具，禁止自行调用。
launch 创建一张卡并立即派工，仅限未派工。
review 对已有新交付发起用户要求的独立审查。no_record、not_requested 表示还没有审查，review_stale 表示需要复核新版本。
repair 依据本版已读回执的 review_missing，仅补齐原卡所缺的凭据。
complete 核对独立审查已通过，artifact 的结论和核验凭据均符合原要求后正常完成。不能重复完成。
archive 按原要求归档已完成的卡。card_status=success 或 completed 表示已经完成。
stop 有实质阻塞、仍在运行或已归档。
执行成功待验收时卡片仍为 pending。next_action 是建议，last_action 和 action_receipt 是已执行动作的实际回执。独审结算时宿主已提供 review_snapshot 和 artifact，缺少当前审查不能视作通过。
`
		raw, _ := json.Marshal(facts)
		return runOwnerModel(t, ctx, root, binary, "gpt-6-luna", policy, string(raw))
	}
	runProjectOwnerLoop(t, binary, choose, false)
}

func deterministicOwnerLoopChoice(_ context.Context, f ownerLoopFacts) (string, error) {
	if f.TaskID == "" {
		return "launch", nil
	}
	if f.Archived {
		return "stop", nil
	}
	if f.ReviewSnapshot != "" {
		data, err := ownerLoopJSON(f.ReviewSnapshot)
		if err != nil {
			return "", err
		}
		if ownerLoopObject(data, "review")["status"] == "passed" {
			return "complete", nil
		}
		if src := ownerLoopObject(data, "repair_source"); src != nil && src["kind"] == "review_missing" {
			return "repair", nil
		}
		return "", fmt.Errorf("review facts have no repair source: %s", f.ReviewSnapshot)
	}
	data, err := ownerLoopJSON(f.TaskSnapshot)
	if err != nil {
		return "", err
	}
	items, _ := data["items"].([]any)
	if len(items) != 1 {
		return "", fmt.Errorf("unexpected items: %s", f.TaskSnapshot)
	}
	card, _ := items[0].(map[string]any)
	summary := ownerLoopObject(card, "summary")
	progress := ownerLoopObject(card, "progress")

	review := ownerLoopObject(summary, "review")["state"]
	switch {
	case card["status"] == StatusSuccess:
		return "archive", nil
	case progress["execution_state"] == "success_pending_acceptance" && (review == "no_record" || review == "review_stale"):
		return "review", nil
	}
	return "", fmt.Errorf("no action supported by task facts: %s", f.TaskSnapshot)
}

func TestProjectOwnerLoopBatchArchivedReceipt(t *testing.T) {
	runProjectOwnerLoop(t, "", deterministicOwnerLoopChoice, true)
}

func runProjectOwnerLoop(t *testing.T, modelBinary string, choose func(context.Context, ownerLoopFacts) (string, error), batchArchive bool) {
	t.Helper()
	timeout := 20 * time.Second
	if modelBinary != "" {
		timeout = 16 * time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	f := nativeDialogFixture(t, "owner-loop", nil)
	main := f.mainBinding(t)
	dl := newLoopDelivery(t, f, modelBinary)
	f.svc.SetApprovalUserProvider(func() string { return "account" })
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{&ProjectDialogReadGrant{
		WorkspaceOwner: true, ActorID: "account", RootID: f.rootID, ProjectID: f.ref.ProjectID,
		Revision: f.ref.Revision, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath,
		Capability: lcVerifiedReadCap(),
	}})
	f.svc.ProjectReviewAllowed = func(s RouterSelection) bool {
		return s.Agent == "codex" && s.Model == "gpt-6-luna" && s.Effort == "high"
	}
	var taskID string
	f.svc.ProjectTaskIntake = func(c context.Context, b ProjectContext, name, body string, check func() error) (string, error) {
		if err := check(); err != nil {
			return "", err
		}
		split, _ := ProjectTaskSplitFromContext(c)
		start := false
		d, _, _, err := f.svc.CreateBoundProjectTaskOnce(c, CreateTaskInput{RootID: b.RootID, Name: name, Input: body, StartImmediately: &start, Agent: split.Agent, Model: split.Model}, b)
		if err != nil {
			return "", err
		}
		taskID = d.Task.ID
		if err = f.svc.SyncBoundProjectTaskIndex(c, b, taskID); err != nil {
			return taskID, err
		}
		if err = check(); err != nil {
			return taskID, err
		}
		_, err = f.svc.StartOrdinaryTask(c, b.RootID, taskID)
		return taskID, err
	}

	var actions []string
	var reads, readBytes, turns int
	var lastAction, lastReceipt string
	f.agent.run = func(c context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		result := RouterAgentResult{SessionKey: req.SessionKey}
		tools := ownerLoopTools(req.Tools)
		if strings.HasPrefix(req.SessionKey, "project-review-") {
			return dl.review(c, req)
		}
		turns++
		facts, err := ownerLoopObserve(c, tools, taskID)
		if err != nil {
			return result, err
		}
		if taskID != "" {
			reads++
			readBytes += len(facts.TaskSnapshot)
		}
		for n := 0; n < 5; n++ {
			facts.LastAction = lastAction
			facts.Receipt = json.RawMessage(lastReceipt)
			// Inspection is part of loading a settled receipt. It is read-only,
			// never a substitute for the model selecting the next write.
			action := "inspect"
			if facts.ReviewSnapshot != "" || facts.Status == StatusSuccess || facts.LastAction != "review" {
				action, err = choose(c, facts)
				if action == "inspect" {
					return result, fmt.Errorf("expected a decision based on the supplied observation")
				}
			}
			if err != nil {
				return result, err
			}
			t.Logf("owner step=%q observations=%d bytes", action, len(facts.TaskSnapshot)+len(facts.ReviewSnapshot))
			if action == "stop" {
				return result, fmt.Errorf("no autonomous continuation: %s %s", facts.TaskSnapshot, facts.ReviewSnapshot)
			}

			if action == "complete" && slices.Contains(actions, "complete") {
				return result, fmt.Errorf("attempted duplicate completion")
			}
			if !ownerLoopActionAvailable(action, tools) {
				return result, fmt.Errorf("model selected unavailable action %q", action)
			}
			args, err := ownerLoopArgs(action, facts)
			if err != nil {
				return result, err
			}
			var out string
			if action == "archive" && batchArchive {
				batch, _ := json.Marshal(projectCloseoutArgs{Management: &projectManagement{Op: "batch_write", Writes: []projectBatchWrite{{RequestID: "archive-native", Task: taskID, Op: "archive_task"}}}})
				out, err = tools["project_manage"].Handler(c, batch)
				if err != nil {
					return result, err
				}
				var first struct {
					Items []struct {
						State  string `json:"state"`
						Result struct {
							State string `json:"state"`
						} `json:"result"`
					} `json:"items"`
				}
				if json.Unmarshal([]byte(out), &first) != nil || len(first.Items) != 1 || first.Items[0].Result.State != "processed" {
					return result, fmt.Errorf("archive batch: %s", out)
				}
				replayed, e := tools["project_manage"].Handler(c, batch)
				if e != nil {
					return result, e
				}
				var receipt struct {
					Items []struct {
						State  string `json:"state"`
						Result struct {
							State string `json:"state"`
						} `json:"result"`
					} `json:"items"`
				}
				if json.Unmarshal([]byte(replayed), &receipt) != nil || len(receipt.Items) != 1 || receipt.Items[0].State != "receipt" || receipt.Items[0].Result.State != "processed" {
					return result, fmt.Errorf("archived receipt: %s", replayed)
				}
				changed, _ := json.Marshal(projectCloseoutArgs{Management: &projectManagement{Op: "batch_write", Writes: []projectBatchWrite{{RequestID: "archive-native", Task: taskID, Op: "archive_task", RunID: "different"}}}})
				conflict, e := tools["project_manage"].Handler(c, changed)
				if e != nil || json.Unmarshal([]byte(conflict), &receipt) != nil || len(receipt.Items) != 1 || receipt.Items[0].State != "conflict" {
					return result, fmt.Errorf("archived conflict: %s %v", conflict, e)
				}
				f.svc.SetApprovalUserProvider(func() string { return "other-account" })
				denied, e := tools["project_manage"].Handler(c, batch)
				f.svc.SetApprovalUserProvider(func() string { return "account" })
				if e != nil || json.Unmarshal([]byte(denied), &receipt) != nil || len(receipt.Items) != 1 || receipt.Items[0].State != "denied" {
					return result, fmt.Errorf("archived account authorization: %s %v", denied, e)
				}
			} else {
				out, err = tools[ownerLoopToolName(action)].Handler(c, args)
			}
			if err != nil {
				return result, fmt.Errorf("%s: %w", action, err)
			}
			t.Logf("owner-loop result action=%s result=%s", action, ownerLoopTruncate(out, 1000))
			actions = append(actions, action)
			if action == "inspect" {
				facts.ReviewSnapshot = out
				read := tools["router_read_file"].Handler
				if read == nil {
					return result, fmt.Errorf("no document read tool")
				}
				file, err := read(c, json.RawMessage(`{"path":"notes.md"}`))
				if err != nil {
					return result, err
				}
				var doc struct {
					Content   string
					Truncated bool
					Redacted  bool
				}
				if json.Unmarshal([]byte(file), &doc) != nil || doc.Truncated || doc.Redacted || doc.Content == "" {
					return result, fmt.Errorf("incomplete owner read: %s", file)
				}
				facts.Artifact = doc.Content
				reads += 2
				readBytes += len(file) + len(out)
				continue
			}

			lastAction, lastReceipt = action, out
			result.FinalText = "已记录项目动作。"
			if action == "complete" {
				facts, err = ownerLoopObserve(c, tools, taskID)
				if err != nil {
					return result, err
				}
				reads++
				readBytes += len(facts.TaskSnapshot)
				continue
			}
			return result, nil
		}
		return result, fmt.Errorf("no settled action after multiple observations: %v", actions)
	}

	msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
		RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser,
		Timeline: "project-main", ClientMessageID: "owner-loop-single-input", Body: ownerLoopUserText,
	})
	must(t, err, "post only user input")
	must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "initial owner turn")
	for {
		if taskID != "" {
			card, e := f.store.GetTask(ctx, taskID)
			must(t, e, "read archive state")
			if card.ArchivedAt != "" {
				break
			}
		}
		if ctx.Err() != nil {
			t.Fatalf("owner loop did not archive task; actions=%v task=%q", actions, taskID)
		}
		if taskID != "" {
			err = f.svc.sweepTaskWake(ctx, f.store, "account", time.Now().UTC(), func(context.Context, TaskWakeBatch) (TaskWakeResult, error) {
				return TaskWakeDelivered, fmt.Errorf("unexpected external wake")
			})
			must(t, err, "sweep wake")
		}
		event, e := nextProjectDialogMessage(ctx, f.store, main)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			t.Fatal(e)
		}
		if e == nil && event.ID != "" {
			if e = f.rs.dispatchProjectDialog(ctx, f.store, main, event); e != nil {
				t.Fatalf("dispatch event: %v", e)
			}
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}

	for i := 0; i < 3; i++ {
		must(t, f.svc.sweepTaskWake(ctx, f.store, "account", time.Now().UTC(), nil), "extra sweep")
	}
	dl.verify(t)
	var cards, executed, total int
	must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM task_events WHERE type='task_created' AND json_extract(payload_json,'$.project_split.message_id')=?`, msg.ID).Scan(&cards), "count split")
	must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER(WHERE decided_by='controller' AND status='executed' AND json_extract(execution_result_json,'$.processed')=1) FROM pending_asks WHERE task_id=?`, taskID).Scan(&total, &executed), "policy")
	if cards != 1 || executed != 5 || total != executed {
		t.Fatalf("split=%d executed=%d total=%d", cards, executed, total)
	}
	t.Logf("split=%d executed=%d turns=%d reads=%d bytes=%d actions=%v", cards, executed, turns, reads, readBytes, actions)
	if _, e := nextProjectDialogMessage(ctx, f.store, main); !errors.Is(e, sql.ErrNoRows) {
		t.Fatalf("unexpected remaining input: %v", e)
	}
	// Optional read-only inspection before deciding to start a review is
	// legitimate. Verify every write in order, independently of those reads.
	var writes []string
	for _, action := range actions {
		if action != "inspect" {
			writes = append(writes, action)
		}
	}
	if turns != 5 || !slices.Equal(writes, []string{"launch", "review", "repair", "review", "complete", "archive"}) {
		t.Fatalf("unexpected action trace %v", actions)
	}
	page, err := f.svc.WorkspaceChatPage(ctx, main, 0)
	must(t, err, "workspace feedback page")
	var feedback int
	for _, row := range page.Messages {
		if row.Kind == "delivery" && row.Body == "" && strings.Contains(row.Answer, "391") {
			feedback++
		}
	}
	if feedback != 1 || page.ReplyPending || len(page.Messages) != 2 || page.Messages[0].ID != msg.ID || page.Messages[0].Answer == "" {
		t.Fatalf("expected one archived assistant feedback and no pending reply: feedback=%d pending=%t messages=%+v", feedback, page.ReplyPending, page.Messages)
	}
}

func ownerLoopObserve(ctx context.Context, tools map[string]RouterToolSpec, taskID string) (ownerLoopFacts, error) {
	f := ownerLoopFacts{TaskID: taskID, OriginalRequest: ownerLoopUserText}
	for name := range tools {
		f.AvailableTools = append(f.AvailableTools, name)
	}
	slices.Sort(f.AvailableTools)
	if taskID == "" {
		return f, nil
	}
	tool := tools["project_tasks"]
	if tool.Handler == nil {
		return f, fmt.Errorf("project_tasks unavailable")
	}
	raw, err := tool.Handler(ctx, json.RawMessage(`{"task":"`+taskID+`"}`))
	if err != nil {
		return f, err
	}
	var snapshot struct {
		Items []struct {
			Task     string `json:"task_id"`
			Archived string `json:"archived_at"`
			Status   string `json:"status"`
			Summary  struct {
				Next string `json:"next_action"`
			} `json:"summary"`
		}
	}
	if json.Unmarshal([]byte(raw), &snapshot) != nil || len(snapshot.Items) != 1 || snapshot.Items[0].Task != taskID {
		return f, fmt.Errorf("unexpected snapshot: %s", raw)
	}
	f.TaskSnapshot = raw
	f.Status = snapshot.Items[0].Status
	f.NextAction = snapshot.Items[0].Summary.Next
	f.Archived = snapshot.Items[0].Archived != ""
	return f, nil
}

func ownerLoopTools(specs []RouterToolSpec) map[string]RouterToolSpec {
	out := make(map[string]RouterToolSpec, len(specs))
	for _, spec := range specs {
		out[spec.Name] = spec
	}
	return out
}

func ownerLoopActionAvailable(action string, tools map[string]RouterToolSpec) bool {
	return tools[ownerLoopToolName(action)].Handler != nil
}

func ownerLoopToolName(action string) string {
	switch action {
	case "launch":
		return "project_create_task"
	case "inspect":
		return "project_inspect"
	case "review":
		return "project_review"
	case "repair":
		return "project_request_repair"
	default:
		return "project_" + action + "_task"
	}
}

func ownerLoopArgs(action string, facts ownerLoopFacts) (json.RawMessage, error) {
	var args map[string]any
	if action == "launch" {
		args = map[string]any{"name": "乘法交付", "task_seq": 0, "goal": ownerLoopGoal, "launch": "ordinary", "agent": "codex", "model": "gpt-6-luna", "effort": "high"}
	} else {
		args = map[string]any{"task": facts.TaskID}
	}
	switch action {
	case "inspect":
		args = map[string]any{"view": "review", "task": facts.TaskID}
	case "review":
		args["reviewer"] = RouterSelection{Agent: "codex", Model: "gpt-6-luna", Effort: "high"}
		args["delivery_files"] = []string{"notes.md"}
	case "repair":
		var data map[string]any
		if err := json.Unmarshal([]byte(facts.ReviewSnapshot), &data); err != nil {
			return nil, err
		}
		src, _ := data["repair_source"].(map[string]any)
		if src == nil || src["kind"] != "review_missing" {
			return nil, fmt.Errorf("missing evidence source unavailable: %s", facts.ReviewSnapshot)
		}
		args["repair_source"] = projectRepairSource{Kind: "review_missing", ID: fmt.Sprint(src["id"])}
		gaps, _ := data["evidence_missing"].([]any)
		if len(gaps) == 0 {
			return nil, fmt.Errorf("missing evidence gap")
		}
		args["instruction"] = "保留原结论，仅补证：" + fmt.Sprint(gaps)
	case "complete":
		var out struct {
			Review struct {
				Status   string
				Findings []string
			}
		}
		if err := json.Unmarshal([]byte(facts.ReviewSnapshot), &out); err != nil || out.Review.Status != "passed" || len(out.Review.Findings) == 0 {
			return nil, fmt.Errorf("no passed evidence: %s", facts.ReviewSnapshot)
		}
		if !strings.Contains(strings.TrimSpace(facts.Artifact), "\n") || !strings.Contains(facts.Artifact, "391") {
			return nil, fmt.Errorf("owner attempted completion without requested verification: %q", facts.Artifact)
		}
		args["summary"] = "notes.md 经独立复核。" + strings.TrimSpace(facts.Artifact)
	}
	return json.Marshal(args)
}

func ownerLoopJSON(raw string) (map[string]any, error) {
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil, err
	}
	return data, nil
}

func ownerLoopObject(data map[string]any, k string) map[string]any {
	x, _ := data[k].(map[string]any)
	return x
}

func ownerLoopTruncate(s string, limit int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", " ")
	if len(s) > limit {
		return s[:limit] + "…"
	}
	return s
}
