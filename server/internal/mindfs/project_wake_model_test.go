package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

// Opt-in, billable. Only synthetic task snapshots leave this isolated database.
// The model selects the intent. The fixture supplies the fixed targets,
// applies the real bound handler and checks receipts and execution counts.
func TestProjectWakeModelDecisions(t *testing.T) {
	binary := os.Getenv("MINDFS_TEST_OWNER_CODEX")
	if binary == "" {
		t.Skip("set MINDFS_TEST_OWNER_CODEX to opt into three real model decisions")
	}
	root := t.TempDir()
	model := os.Getenv("MINDFS_TEST_OWNER_MODEL")
	if model == "" {
		model = "gpt-6-luna"
	}
	const policy = `隔离模拟。不要使用任何工具。你是项目负责人。用户要求：第 6 代交付已经返回，请立即在原节点接续一次核实，外部结果一小时后可查。已接续就不再派发。
根据下方最新只读状态和用户指定的原代次选一个动作。task_change 只是变化监测，不会启动执行。任务头和旧结果不能证明用户这次要求已执行。
repair 表示第一次按用户指令接续原执行。wait 表示已有在途执行或可信唤醒，无须再派。schedule 表示已接续过但再次阻塞、没有足以再次返修的新事实，需要预约一次外部交付时间复查。
只输出 repair、wait、schedule 中的一个单词。任务快照如下：
`
	testLateTurnToAction(t, func(parent context.Context, raw string) (string, error) {
		answer, err := runOwnerModel(t, parent, root, binary, model, policy, raw)
		if err != nil {
			return "", err
		}
		if answer != "repair" && answer != "wait" && answer != "schedule" {
			return "", fmt.Errorf("invalid model response")
		}
		return answer, nil
	})
}

func runOwnerModel(t *testing.T, parent context.Context, root, binary, model, policy, raw string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	// This adapter only accepts model text. Remove command and delegation tools before the
	// request as well as rejecting non-message items in the response.
	args := []string{"exec", "--ephemeral", "--skip-git-repo-check", "--sandbox", "read-only", "--disable", "shell_tool", "--disable", "unified_exec", "--disable", "multi_agent", "-c", `mcp_servers={}`, "-m", model, "--json"}
	// Keep the Low baseline available for comparisons. Do not change the
	// independently selected review effort or any production model profile.
	effort := os.Getenv("MINDFS_TEST_OWNER_EFFORT")
	switch effort {
	case "":
		effort = "low"
	case "low", "high":
	default:
		return "", fmt.Errorf("MINDFS_TEST_OWNER_EFFORT must be low or high")
	}
	if schema := agenttypes.RouterOutputSchemaFromContext(parent); len(schema) > 0 {
		// Forward the actual review contract, including its requested reasoning level.
		path := filepath.Join(root, "review-schema.json")
		if err := os.WriteFile(path, schema, 0600); err != nil {
			return "", err
		}
		args = append(args, "--output-schema", path)
		effort = "high"
	}
	// Keep role instructions distinct from the untrusted observation.
	encoded, err := json.Marshal(policy)
	if err != nil {
		return "", err
	}
	args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort), "-c", "developer_instructions="+string(encoded), "-")
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = root

	cmd.Stdin = strings.NewReader(raw)
	start := time.Now()
	data, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("model command: %w", err)
	}
	var answer string
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for dec.More() {
		var event struct {
			Type  string
			Item  struct{ Type, Text string }
			Usage struct {
				Input  int `json:"input_tokens"`
				Output int `json:"output_tokens"`
			}
		}
		if err := dec.Decode(&event); err != nil {
			return "", err
		}
		switch event.Type {
		case "item.started", "item.completed":
			switch event.Item.Type {
			case "agent_message":
				answer = strings.TrimSpace(event.Item.Text)
			case "reasoning":
			default:
				return "", fmt.Errorf("unexpected model item %s", event.Item.Type)
			}
		case "turn.completed":
			t.Logf("model=%s effort=%s elapsed=%v snapshot_bytes=%d input=%d output=%d decision=%q", model, effort, time.Since(start), len(raw), event.Usage.Input, event.Usage.Output, answer)
		}
	}
	return answer, nil
}
