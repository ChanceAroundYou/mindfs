package app

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"mindfs/server/internal/api"
	"mindfs/server/internal/mindfs"
)

// ownerWorkbenchResponses is a scripted Responses peer, not a model. The real
// SDK transports every tool call and its output, including independent review.
type ownerWorkbenchResponses struct {
	mu                 sync.Mutex
	active             bool
	phase, reviewPhase int
	app                *api.AppContext
	root               string
	task               string
	verifiedCommit     string
}

func workbenchCall(name, id string, args any) string {
	encoded, _ := json.Marshal(args)
	item, _ := json.Marshal(map[string]any{"type": "function_call", "name": name, "id": "fc_" + id, "call_id": id, "arguments": string(encoded)})
	return string(item)
}
func workbenchText(id, value string) string {
	item, _ := json.Marshal(map[string]any{"type": "message", "id": "msg_" + id, "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": value}}})
	return string(item)
}
func workbenchOutput(raw []byte, callID string) (string, bool) {
	var request struct {
		Input []struct {
			Type   string          `json:"type"`
			CallID string          `json:"call_id"`
			Output json.RawMessage `json:"output"`
		} `json:"input"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return "", false
	}
	for _, item := range request.Input {
		if item.Type != "function_call_output" || item.CallID != callID {
			continue
		}
		var value string
		if json.Unmarshal(item.Output, &value) == nil {
			return value, true
		}
		return string(item.Output), true
	}
	return "", false
}

func workbenchReviewCommit(output string) (string, error) {
	var evidence struct {
		VerifiedCommit           string `json:"verified_commit"`
		VerifiedSinglePathChange string `json:"verified_single_path_change"`
	}
	if json.Unmarshal([]byte(output), &evidence) != nil || evidence.VerifiedCommit == "" {
		return "", fmt.Errorf("independent reviewer received no verified_commit")
	}
	if evidence.VerifiedSinglePathChange != "added" {
		return "", fmt.Errorf("independent reviewer did not receive verified_single_path_change=added: %q", evidence.VerifiedSinglePathChange)
	}
	return evidence.VerifiedCommit, nil
}

func TestOwnerWorkbenchOutputCorrelation(t *testing.T) {
	request := map[string]any{"input": []any{
		map[string]any{"type": "function_call_output", "call_id": "old", "output": `{"verified_single_path_change":"added"}`},
		map[string]any{"type": "function_call", "call_id": "target", "arguments": "{}"},
	}}
	raw, _ := json.Marshal(request)
	if _, ok := workbenchOutput(raw, "target"); ok {
		t.Fatal("accepted another call's output")
	}
	request["input"] = append(request["input"].([]any), map[string]any{"type": "function_call_output", "call_id": "target", "output": `{"verified_commit":"actual"}`})
	raw, _ = json.Marshal(request)
	if output, ok := workbenchOutput(raw, "target"); !ok || !strings.Contains(output, `"verified_commit":"actual"`) {
		t.Fatalf("matched output %q %t", output, ok)
	}
	output, _ := workbenchOutput(raw, "target")
	if _, err := workbenchReviewCommit(output); err == nil {
		t.Fatal("accepted another call's single-path evidence")
	}
	for _, tc := range []struct {
		output string
		wantOK bool
	}{
		{`{"verified_commit":"actual"}`, false},
		{`{"verified_commit":"actual","verified_single_path_change":"modified"}`, false},
		{`{"verified_commit":"actual","verified_single_path_change":"added"}`, true},
	} {
		commit, err := workbenchReviewCommit(tc.output)
		if (err == nil) != tc.wantOK || tc.wantOK && commit != "actual" {
			t.Fatalf("review evidence %s: commit=%q err=%v", tc.output, commit, err)
		}
	}
}
func (s *ownerWorkbenchResponses) next(ctx context.Context, raw []byte, names map[string]bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return workbenchText("history", "合成历史答复"), nil
	}
	hasOutput := func(id string) bool { _, ok := workbenchOutput(raw, id); return ok }
	if !names["project_create_task"] {
		switch s.reviewPhase {
		case 0:
			if !names["router_read_file"] {
				return "", fmt.Errorf("independent reviewer has no file tool")
			}
			for _, want := range []string{"报告提交哈希、文件内容和验证结果", "notes.md 已提交", "git show HEAD:notes.md"} {
				if !strings.Contains(string(raw), want) {
					return "", fmt.Errorf("independent review request missing worker context %q", want)
				}
			}
			s.reviewPhase = 1
			return workbenchCall("router_read_file", "review_read", map[string]any{"path": "notes.md"}), nil
		case 1:
			output, ok := workbenchOutput(raw, "review_read")
			if !ok || !strings.Contains(output, "391") {
				return "", fmt.Errorf("independent reviewer did not receive artifact")
			}
			commit, err := workbenchReviewCommit(output)
			if err != nil {
				return "", err
			}
			s.verifiedCommit = commit
			s.reviewPhase = 2
			return workbenchText("review", `{"verdict":"pass","findings":["notes.md 结论及验算式均为 391"],"missing":[],"evidence_missing":[],"defect":null}`), nil
		default:
			return "", fmt.Errorf("unexpected reviewer request")
		}
	}
	// Only the initial user turn (including its tool result) can edit.
	// The remaining owner requests are triggered by background events.
	wantEdit := runtime.GOOS == "linux" && s.phase < 2
	if names["project_edit_document"] != wantEdit {
		return "", fmt.Errorf("unexpected project_edit_document binding in phase %d", s.phase)
	}
	switch s.phase {
	case 0:
		s.phase = 1
		return workbenchCall("project_create_task", "create", map[string]any{"name": "合成乘法交付", "task_seq": 0, "goal": "计算 17 乘 23，将结论和独立验算写入 notes.md 并提交。报告提交哈希、文件内容和验证结果。", "launch": "ordinary", "agent": "codex"}), nil
	case 1:
		if !hasOutput("create") {
			return "", fmt.Errorf("missing create function_call_output")
		}
		tasks, err := s.app.Kanban.ListTasks(ctx, s.root, mindfs.ListTasksOptions{})
		if err != nil || len(tasks) != 1 {
			return "", fmt.Errorf("created task: %v %v", tasks, err)
		}
		s.task = tasks[0].ID
		output, _ := workbenchOutput(raw, "create")
		if !strings.Contains(output, s.task) {
			return "", fmt.Errorf("create output does not identify task")
		}
		s.phase = 2
		return workbenchText("initial", "已受理合成乘法交付。"), nil
	case 2:
		s.phase = 3
		return workbenchCall("project_review", "review", map[string]any{"task": s.task, "reviewer": map[string]any{"agent": "codex", "model": "gpt-6-luna", "effort": "high"}, "delivery_files": []string{"notes.md"}}), nil
	case 3:
		if !hasOutput("review") {
			return "", fmt.Errorf("missing review function_call_output")
		}
		s.phase = 4
		return workbenchText("review_started", "已发起独立复核。"), nil
	case 4:
		s.phase = 5
		return workbenchCall("project_inspect", "inspect", map[string]any{"task": s.task, "view": "review"}), nil
	case 5:
		output, ok := workbenchOutput(raw, "inspect")
		if !ok || !strings.Contains(output, "passed") {
			return "", fmt.Errorf("passed review not available")
		}
		s.phase = 6
		return workbenchCall("router_read_file", "owner_read", map[string]any{"path": "notes.md"}), nil
	case 6:
		output, ok := workbenchOutput(raw, "owner_read")
		if !ok || !strings.Contains(output, "391") {
			return "", fmt.Errorf("owner did not receive artifact")
		}
		s.phase = 7
		return workbenchCall("project_complete_task", "complete", map[string]any{"task": s.task, "summary": "notes.md 经独立复核：17 × 23 = 391，验算 340 + 51 = 391。"}), nil
	case 7:
		if !hasOutput("complete") {
			return "", fmt.Errorf("missing complete function_call_output")
		}
		s.phase = 8
		return workbenchCall("project_archive_task", "archive", map[string]any{"task": s.task}), nil
	case 8:
		if !hasOutput("archive") {
			return "", fmt.Errorf("missing archive function_call_output")
		}
		s.phase = 9
		return workbenchText("archived", "已完成并归档。"), nil
	default:
		return workbenchText("settled", "已处理后台事件。"), nil
	}
}
