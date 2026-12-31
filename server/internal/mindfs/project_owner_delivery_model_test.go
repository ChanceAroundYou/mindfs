package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type deliveryComputeResult struct {
	answer string
	err    error
}

type isolatedDeliveryWorker struct {
	calls    atomic.Int32
	complete chan deliveryComputeResult
	compute  func(context.Context, string) (string, error)
}

func (*isolatedDeliveryWorker) EnsureWorkflowNodeSession(context.Context, WorkflowNodeExecution) (string, error) {
	return "isolated-delivery", nil
}
func (w *isolatedDeliveryWorker) RunWorkflowNode(ctx context.Context, e WorkflowNodeExecution) (WorkflowNodeResult, error) {
	if w.calls.Add(1) != 1 {
		return WorkflowNodeResult{}, fmt.Errorf("duplicate worker")
	}
	answer, err := w.compute(ctx, e.Prompt)
	w.complete <- deliveryComputeResult{answer, err}
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, SessionKey: "isolated-delivery", Output: map[string]any{"summary": answer}}, err
}

func TestProjectOwnerDeliveryModel(t *testing.T) {
	binary := os.Getenv("MINDFS_TEST_OWNER_CODEX")
	if binary == "" {
		t.Skip("opt-in isolated model calls")
	}
	root := t.TempDir()
	model := func(ctx context.Context, role, input string) (string, error) {
		return runOwnerModel(t, ctx, root, binary, "gpt-6-luna", "独立隔离试验。不要使用工具。"+role+"\n", input)
	}
	testProjectOwnerDelivery(t, model)
}

func TestProjectOwnerDeliveryRoundTrip(t *testing.T) {
	testProjectOwnerDelivery(t, func(ctx context.Context, role, input string) (string, error) {
		if strings.Contains(role, "执行者") {
			return "391", nil
		}
		if strings.Contains(role, "派工") {
			return "计算17乘23，只输出整数", nil
		}
		if !strings.Contains(input, "391") {
			return "", fmt.Errorf("delivery missing")
		}
		return "checked:391", nil
	})
}

// Exercise a real ordinary launch and lifecycle events. The adapter is local
// to this test, and the only work item is a fresh, synthetic arithmetic task.
func testProjectOwnerDelivery(t *testing.T, model func(context.Context, string, string) (string, error)) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	f := nativeDialogFixture(t, "model-delivery", nil)
	main := f.mainBinding(t)
	f.svc.SetApprovalUserProvider(func() string { return "account" })
	f.svc.SetApprovalCreator(&recordingMindfsApprovalCreator{})
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{&ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: "account", RootID: f.rootID, ProjectID: f.ref.ProjectID, Revision: f.ref.Revision, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()}})
	worker := &isolatedDeliveryWorker{complete: make(chan deliveryComputeResult, 1), compute: func(ctx context.Context, prompt string) (string, error) {
		if !strings.Contains(prompt, "17") || !strings.Contains(prompt, "23") {
			return "", fmt.Errorf("missing task input")
		}
		return model(ctx, "你是执行者，读取派发的乘法问题。只输出计算结果的十进制整数。", prompt)
	}}
	f.svc.SetWorkflowNodeRunner(worker)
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
	turns := 0
	f.agent.run = func(c context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turns++
		result := RouterAgentResult{SessionKey: req.SessionKey}
		if turns == 1 {
			goal, err := model(c, "你负责派工。把用户要求改写成包含两个输入数字的简短乘法计算指令，不给出答案。只输出指令。", req.Prompt)
			if err != nil || !strings.Contains(goal, "17") || !strings.Contains(goal, "23") {
				return result, fmt.Errorf("plan %q %v", goal, err)
			}
			for _, tool := range req.Tools {
				if tool.Name != "project_create_task" {
					continue
				}
				raw, _ := json.Marshal(map[string]any{"launch": "ordinary", "name": "核算", "goal": goal, "agent": "codex", "model": "gpt-6-luna"})
				out, err := tool.Handler(c, raw)
				if err != nil || !strings.Contains(out, "ordinary_launch_checked") {
					return result, fmt.Errorf("launch %q %v", out, err)
				}
				result.FinalText = "已提交核算。"
				return result, nil
			}
			return result, fmt.Errorf("no launch tool")
		}
		if !strings.Contains(req.Prompt, taskID) {
			return result, fmt.Errorf("missing task event")
		}
		receipt, ok, err := f.svc.OrdinaryLaunchReceipt(c, f.rootID, taskID)
		if err != nil || !ok {
			return result, fmt.Errorf("receipt %v", err)
		}
		nodes, err := f.store.ListRunflowNodes(c, receipt.RunID)
		if err != nil || len(nodes) != 1 || nodes[0].Status != RunflowNodeSuccess {
			return result, fmt.Errorf("execution %+v %v", nodes, err)
		}
		proof, _ := json.Marshal(nodes[0].Output)
		if !strings.Contains(string(proof), "391") {
			return result, fmt.Errorf("unexpected evidence %s", proof)
		}
		answer, err := model(c, "你负责核验，独立计算 17 乘 23，与节点输出 JSON 的 summary 字段中的整数比较。正确则只输出 checked:实际整数，错误则只输出 fail。", string(proof))
		if err != nil || answer != "checked:391" {
			return result, fmt.Errorf("verification %s %v", answer, err)
		}
		result.FinalText = answer
		return result, nil
	}
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "only-input", Body: "请派一位执行者计算17乘23，只需返回整数，并在交付后复核。"})
	must(t, err, "input")
	must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "initial")
	select {
	case v := <-worker.complete:
		if v.err != nil || v.answer != "391" {
			t.Fatalf("worker result %q: %v", v.answer, v.err)
		}
	case <-time.After(100 * time.Second):
		t.Fatal("worker timeout")
	}
	receipt, ok, err := f.svc.OrdinaryLaunchReceipt(ctx, f.rootID, taskID)
	if err != nil || !ok {
		t.Fatalf("receipt %v", err)
	}
	waitForCondition(t, func() bool {
		ns, err := f.store.ListRunflowNodes(ctx, receipt.RunID)
		return err == nil && len(ns) == 1 && ns[0].Status == RunflowNodeSuccess
	})
	for i := 0; i < 5; i++ {
		err := f.svc.sweepTaskWake(ctx, f.store, "account", time.Now().UTC().Add(time.Minute*time.Duration(i+1)), func(context.Context, TaskWakeBatch) (TaskWakeResult, error) {
			return TaskWakeDelivered, fmt.Errorf("unexpected external delivery")
		})
		must(t, err, "sweep")
		event, err := nextProjectDialogMessage(ctx, f.store, main)
		if event.ID != "" && err == nil {
			must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, event), "event turn")
		}
	}
	if turns != 2 || worker.calls.Load() != 1 {
		t.Fatalf("missing or duplicate settlement turns=%d workers=%d", turns, worker.calls.Load())
	}
	t.Log("one user input, one ordinary launch, one worker result, one owner verification")
}
