//go:build !windows

package api

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

func codexProjectErrorRecoveryItem(t *testing.T, attempt int, input json.RawMessage) string {
	t.Helper()
	switch attempt {
	case 1:
		return `{"type":"function_call","name":"router_read_file","id":"fc_error","arguments":"{\"path\":\"missing.txt\"}","call_id":"call_error"}`
	case 2:
		output, ok := codexProjectCallOutput(input, "call_error")
		if !ok || !strings.Contains(output, "missing.txt") || !strings.Contains(output, "no such file or directory") {
			t.Errorf("original failed call output is missing its call_id or error: %s", input)
		}
		return `{"type":"function_call","name":"router_read_file","id":"fc_recover","arguments":"{\"path\":\"note.txt\"}","call_id":"call_recover"}`
	case 3:
		output, ok := codexProjectCallOutput(input, "call_recover")
		if !ok || !strings.Contains(output, "project-evidence") {
			t.Errorf("follow-up call output is missing its call_id or evidence: %s", input)
		}
		return `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"recovered"}]}`
	default:
		t.Errorf("unexpected provider request %d", attempt)
		return `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"unexpected"}]}`
	}
}

func codexProjectCallOutput(input json.RawMessage, callID string) (string, bool) {
	var items []struct {
		Type   string          `json:"type"`
		CallID string          `json:"call_id"`
		Output json.RawMessage `json:"output"`
	}
	if json.Unmarshal(input, &items) != nil {
		return "", false
	}
	for _, item := range items {
		if item.Type != "function_call_output" || item.CallID != callID {
			continue
		}
		var output string
		if json.Unmarshal(item.Output, &output) == nil {
			return output, true
		}
		return string(item.Output), true
	}
	return "", false
}

func TestProjectCloseoutToolWhitelist(t *testing.T) {
	for _, name := range []string{"project_manage", "project_record_acceptance", "project_complete_task", "project_archive_task", "project_request_repair", "project_control_node", "project_review", "project_schedule_check", "project_control_run"} {
		handler := func(context.Context, json.RawMessage) (string, error) { return "", nil }
		if !projectWriteTool(name) {
			t.Fatalf("%s not recognized as write", name)
		}
		specs := []mindfs.RouterToolSpec{{Name: name, Class: mindfs.RouterToolWrite, Handler: handler}}
		if err := checkProjectTools(specs, routerAgentToolSpecs(specs)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		specs[0].Class = mindfs.RouterToolRead
		if err := checkProjectTools(specs, routerAgentToolSpecs(specs)); err == nil {
			t.Fatalf("%s accepted as read", name)
		}
	}
	if projectWriteTool("project_unknown") {
		t.Fatal("unknown write tool accepted")
	}
}

// Explicit opt-in real provider sample. It enters through the project dialog,
// uses the configured Codex credentials and current bound tools, and has no
// helper-side fact prefetch or action executor.
func TestLCProjectCodexRealModelReadLoop(t *testing.T) {
	if os.Getenv("MINDFS_TEST_PROJECT_CODEX_REAL") != "1" {
		t.Skip("set MINDFS_TEST_PROJECT_CODEX_REAL=1 to run the real project SDK sample")
	}
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex app-server unavailable")
	}
	rootDir := t.TempDir()
	const evidence = "mindfs-real-project-sdk-evidence-74b5b9"
	if err := os.WriteFile(filepath.Join(rootDir, "sample.txt"), []byte(evidence), 0600); err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := dirs.Upsert(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, Agents: pool, AccountDir: t.TempDir()}
	defer app.ReleaseRootResources(root.ID)
	svc := mindfs.NewService(singleRootProviderT{root: root})
	app.Kanban = svc
	svc.SetRouterAgent(app)
	model := strings.TrimSpace(os.Getenv("MINDFS_TEST_PROJECT_CODEX_MODEL"))
	if model == "" {
		model = "gpt-6.3-astra"
	}
	svc.SetRouterConfig(mindfs.RouterConfig{Agent: "codex", Model: model, Mode: mindfs.RouterModeRoute})
	defer svc.RouterServiceForRoot(root.ID).Close()
	ref := projectref.ProjectRef{ProjectID: "proj_real_codex", RootID: root.ID, NodeID: "local", RootInstance: "real-sample", Revision: 1}
	cap, err := app.ProjectCodexReadCapability(mindfs.ProjectDialogReadGrantRequest{Adapter: "codex", ProjectID: ref.ProjectID, ContextKey: mindfs.ProjectMainContextKey, RootPath: root.RootPath})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetApprovalUserProvider(func() string { return "real-sample-owner" })
	svc.SetProjectDialogReadGrant(&mindfs.ProjectDialogReadGrant{ActorID: "real-sample-owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	msg, queued, err := svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{
		RootID: root.ID, Ref: ref, Origin: mindfs.ProjectDialogOriginUser, Source: "test",
		ClientMessageID: "real-project-sdk-read",
		Body:            "请先调用 router_read_file 读取 definitely-missing.txt。收到工具拒绝后，继续调用 router_read_file 读取 sample.txt，再准确回复文件中的唯一字符串。不要猜测，也不要调用写工具。",
	})
	if err != nil || !queued {
		t.Fatalf("post real-model sample: queued=%v err=%v", queued, err)
	}
	result, err := svc.RunProjectDialogTurn(ctx, msg, 2*time.Minute)
	if err != nil {
		t.Fatalf("real project SDK turn: %v", err)
	}
	if !strings.Contains(result.Result.FinalText, evidence) {
		t.Fatalf("real model did not return file evidence: %q", result.Result.FinalText)
	}
	records, err := svc.ProjectToolHistory(ctx, result.Context, "real-sample-owner", []string{msg.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reads, failedReads, completedReads, writes := 0, 0, 0, 0
	for _, record := range records {
		_, write := types.ProjectToolClass(record.Name)
		if write {
			writes++
		}
		if record.Name == "router_read_file" {
			reads++
			switch record.Status {
			case "failed":
				failedReads++
			case "complete":
				completedReads++
			}
		}
		if record.Status == "running" {
			t.Errorf("tool receipt did not settle: %+v", record)
		}
	}
	if reads != 2 || failedReads != 1 || completedReads != 1 || writes != 0 || records[0].Status != "failed" || records[1].Status != "complete" {
		t.Fatalf("actual calls=%+v reads=%d failed_reads=%d completed_reads=%d write_receipts=%d", records, reads, failedReads, completedReads, writes)
	}
	t.Logf("real project SDK sample: helper_prefetch=false actual_calls=%+v returned_tool_errors=one_recovered_read write_receipts=none final=%q", records, result.Result.FinalText)
}
