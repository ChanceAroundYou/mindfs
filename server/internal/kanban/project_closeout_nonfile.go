package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// This exact prompt is shown on the human gate before the approval is recorded.
// User approval classifies the delivery; it does not replace independent review.
const projectNonfileGatePrompt = "确认本任务仅交付非文件内容，不包含代码、文件修改或需要文件核验的成果。"
const projectNonfileGateSuffix = "（确认本任务仅交付不包含代码或文件修改的非文件内容；此确认不替代独立核验。）"
const projectNonfilePrefix = "nonfile:v1:"

func projectNonfileGatePromptFor(node WorkflowNode) (string, bool) {
	custom, _ := node.Params["prompt"].(string)
	custom = strings.TrimSpace(custom)
	if node.Params["delivery_kind"] == "nonfile" {
		if custom == "" {
			return "", false
		}
		if strings.HasSuffix(custom, projectNonfileGateSuffix) {
			return custom, true
		}
		return custom + projectNonfileGateSuffix, true
	}
	if custom == projectNonfileGatePrompt {
		return custom, true
	}
	return "", false
}

type projectNonfileSource struct {
	Reference string `json:"evidence_ref"`
	NodeID    string `json:"node_id"`
	Summary   string `json:"-"`
}

func projectNonfileRef(askID string, node RunflowNode, summary string) string {
	enc := base64.RawURLEncoding
	digest := sha256.Sum256([]byte(summary))
	return fmt.Sprintf("%s%s:%s:%d:%s", projectNonfilePrefix, enc.EncodeToString([]byte(askID)), enc.EncodeToString([]byte(node.ID)), node.ExecutionGen, hex.EncodeToString(digest[:]))
}

func projectNonfileEvidence(ctx context.Context, store *TaskStore, task Task, run *Runflow, ref string) (projectNonfileSource, error) {
	fail := func() (projectNonfileSource, error) {
		return projectNonfileSource{}, errors.New("non-file evidence unavailable or changed")
	}
	if store == nil || run == nil || run.ID == "" || run.TaskID != task.ID || task.RootID != store.root.ID || !strings.HasPrefix(ref, projectNonfilePrefix) {
		return fail()
	}
	parts := strings.Split(strings.TrimPrefix(ref, projectNonfilePrefix), ":")
	if len(parts) != 4 {
		return fail()
	}
	askRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return fail()
	}
	nodeRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fail()
	}
	gen, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || gen <= 0 {
		return fail()
	}
	ask, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, string(askRaw))
	if err != nil {
		return fail()
	}
	if ask.RootID != task.RootID || ask.TaskID != task.ID || ask.RunflowID != run.ID || ask.Source != PendingAskSourceWorkflowGate || ask.Kind != PendingAskKindApproval || ask.ActionKind != PendingAskActionWorkflowGate || ask.Status != PendingAskStatusExecuted || ask.DecidedBy != PendingAskActorUser || ask.UserID == "" || ask.DecidedAt == nil || ask.CreatedAt.IsZero() || ask.DecidedAt.Before(ask.CreatedAt) {
		return fail()
	}
	gate, ok := run.Graph.node(ask.NodeID)
	if !ok || gate.Kind != NodeKindHumanGate {
		return fail()
	}
	prompt, eligible := projectNonfileGatePromptFor(gate)
	if !eligible || ask.ActionReason != prompt || ask.ActionSummary != "等待你确认："+prompt || ask.ActionPayload["prompt"] != prompt {
		return fail()
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return fail()
	}
	var node, gateRun RunflowNode
	found, foundGate := false, false
	for _, row := range rows {
		if row.ID == string(nodeRaw) {
			node = row
			found = true
		}
		if ask.DecisionID == "wf-gate:"+row.ID && ask.ID == workflowGatePendingAskID(row.ID) && row.NodeID == ask.NodeID {
			gateRun = row
			foundGate = true
		}
	}
	actor, _ := gateRun.Output["decided_by"].(string)
	if !foundGate || gateRun.RunID != run.ID || gateRun.Status != RunflowNodeSuccess || actor != "user:"+ask.UserID || gateRun.FinishedAt.IsZero() || gateRun.FinishedAt.Before(ask.CreatedAt) {
		return fail()
	}
	if !found || node.RunID != run.ID || node.Status != RunflowNodeSuccess || node.ExecutionGen != gen || node.FinishedAt.IsZero() || node.FinishedAt.After(ask.CreatedAt) {
		return fail()
	}
	linked := false
	for _, edge := range run.Graph.Edges {
		if edge.From == node.NodeID && edge.To == gate.ID {
			linked = true
			break
		}
	}
	if !linked {
		return fail()
	}
	var upstream []struct {
		NodeID  string `json:"graph_node_id"`
		Summary string `json:"summary"`
	}
	data, err := json.Marshal(ask.ActionPayload["upstream"])
	if err != nil || json.Unmarshal(data, &upstream) != nil {
		return fail()
	}
	summary := runflowNodeOutputSummary(node)
	if strings.TrimSpace(summary) == "" {
		return fail()
	}
	matching := 0
	for _, v := range upstream {
		if v.NodeID == node.NodeID && v.Summary == summary {
			matching++
		}
	}
	if matching != 1 {
		return fail()
	}
	if projectNonfileRef(ask.ID, node, summary) != ref {
		return fail()
	}
	return projectNonfileSource{Reference: ref, NodeID: node.NodeID, Summary: summary}, nil
}

// projectNonfileCandidates only exposes bounded references, never result text.
func projectNonfileCandidates(ctx context.Context, store *TaskStore, taskID, runID string) []projectNonfileSource {
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return nil
	}
	run, err := store.RunflowByID(ctx, runID)
	if err != nil || run == nil {
		return nil
	}
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(ctx, PendingAskFilter{RootID: task.RootID, TaskID: taskID, RunflowID: runID, Source: PendingAskSourceWorkflowGate, Status: PendingAskStatusExecuted, Limit: 32})
	if err != nil {
		return nil
	}
	nodes, err := store.ListRunflowNodes(ctx, runID)
	if err != nil {
		return nil
	}
	var out []projectNonfileSource
	for _, ask := range asks {
		if ask.DecidedBy != PendingAskActorUser {
			continue
		}
		for _, node := range nodes {
			if node.Status != RunflowNodeSuccess || node.ExecutionGen <= 0 || !projectHintID(node.NodeID) || len(node.ID) > 128 {
				continue
			}
			summary := runflowNodeOutputSummary(node)
			if summary == "" {
				continue
			}
			ref := projectNonfileRef(ask.ID, node, summary)
			if source, err := projectNonfileEvidence(ctx, store, task, run, ref); err == nil {
				source.Summary = ""
				out = append(out, source)
				if len(out) >= 32 {
					return out
				}
			}
		}
	}
	return out
}
