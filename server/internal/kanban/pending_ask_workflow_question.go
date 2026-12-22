package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const workflowQuestionToolCallPrefix = "workflow-question:"

func workflowQuestionHash(question string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(question)))
	return hex.EncodeToString(sum[:])[:12]
}

func workflowQuestionToolCallID(runflowNodeID string, gen int64, question string) string {
	return workflowQuestionToolCallPrefix + strings.TrimSpace(runflowNodeID) + ":" +
		strconv.FormatInt(gen, 10) + ":" + workflowQuestionHash(question)
}

func parseWorkflowQuestionToolCallID(toolCallID string) (string, bool) {
	toolCallID = strings.TrimSpace(toolCallID)
	if !strings.HasPrefix(toolCallID, workflowQuestionToolCallPrefix) {
		return "", false
	}
	rest := strings.TrimPrefix(toolCallID, workflowQuestionToolCallPrefix)
	last := strings.LastIndex(rest, ":")
	prev := strings.LastIndex(rest[:max(last, 0)], ":")
	if last <= 0 || prev <= 0 {
		return "", false
	}
	rowID := strings.TrimSpace(rest[:prev])
	genPart := rest[prev+1 : last]
	hash := strings.TrimSpace(rest[last+1:])
	if rowID == "" || hash == "" {
		return "", false
	}
	if _, err := strconv.ParseInt(genPart, 10, 64); err != nil {
		return "", false
	}
	return rowID, true
}

func isWorkflowQuestionToolCallID(toolCallID string) bool {
	_, ok := parseWorkflowQuestionToolCallID(toolCallID)
	return ok
}

func workflowQuestionAskID(toolCallID string) string {
	sum := sha256.Sum256([]byte(toolCallID))
	return "ask_wfq_" + hex.EncodeToString(sum[:])[:16]
}

func workflowQuestionSessionKey(row RunflowNode) string {
	if key := strings.TrimSpace(row.SessionKey); key != "" {
		return key
	}
	return fmt.Sprintf("workflow-question-session:%s:%d", row.ID, row.ExecutionGen)
}

func workflowQuestionAskInput(rootID string, run *Runflow, row RunflowNode, question string) PendingAskCreate {
	question = strings.TrimSpace(question)
	toolCallID := workflowQuestionToolCallID(row.ID, row.ExecutionGen, question)
	return PendingAskCreate{
		ID:         workflowQuestionAskID(toolCallID),
		TaskID:     run.TaskID,
		RunflowID:  run.ID,
		NodeID:     row.NodeID,
		Source:     PendingAskSourceNode,
		Kind:       PendingAskKindQuestion,
		SessionKey: workflowQuestionSessionKey(row),
		ToolCallID: toolCallID,
		Questions: []PendingAskQuestion{{
			ID:            "q_0",
			Question:      question,
			AllowFreeText: true,
		}},
		RootID:     rootID,
		DecisionID: toolCallID,
	}
}

// ensureWorkflowBlockedQuestionAsk 把「节点 blocked 并带着问题停下」落成统一
// PendingAsk。同一节点尝试的重复收尾复用同一条记录，不产生第二条待办。
func (s *Service) ensureWorkflowBlockedQuestionAsk(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, row RunflowNode, output map[string]any) error {
	if node.Kind != NodeKindAgent || row.Status != RunflowNodePending ||
		row.PendingReason != RunflowNodePendingReasonAwaitingAnswer || strings.TrimSpace(row.LoopPath) != "" {
		return nil
	}
	question, _ := output["question"].(string)
	question = strings.TrimSpace(question)
	if question == "" {
		return nil
	}
	asks := NewPendingAskStore(store.db)
	if _, err := asks.CreatePendingAsk(ctx, workflowQuestionAskInput(store.root.ID, run, row, question)); err != nil {
		return fmt.Errorf("create workflow question ask for node %s: %w", row.NodeID, err)
	}
	return nil
}

func workflowQuestionAnswerText(answers map[string]string) string {
	if len(answers) == 0 {
		return ""
	}
	ids := make([]string, 0, len(answers))
	for id := range answers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) == 1 {
		return strings.TrimSpace(answers[ids[0]])
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if value := strings.TrimSpace(answers[id]); value != "" {
			parts = append(parts, id+"="+value)
		}
	}
	return strings.Join(parts, "; ")
}

func workflowQuestionAnswerActivityID(ask PendingAsk) string {
	return routerNodeAnswerPrefix + "workflow-question:" + ask.ID
}

func workflowQuestionUserAnswerActivityID(ask PendingAsk) string {
	return "user-answer:workflow-question:" + ask.ID
}

func deliverWorkflowQuestionAnswer(ctx context.Context, answerer ActivityNodeAnswerer, rootID, taskID string, ask PendingAsk, answers map[string]string, activityID string) error {
	rowID, ok := parseWorkflowQuestionToolCallID(ask.ToolCallID)
	if !ok {
		return fmt.Errorf("workflow question ask %s has invalid tool_call_id %q", ask.ID, ask.ToolCallID)
	}
	sessionAnswerer, ok := answerer.(ActivityNodeSessionAnswerer)
	if !ok || sessionAnswerer == nil {
		return fmt.Errorf("workflow question answerer is not configured for ask %s", ask.ID)
	}
	body := workflowQuestionAnswerText(answers)
	if body == "" {
		return fmt.Errorf("workflow question ask %s has no answer text", ask.ID)
	}
	if _, _, err := sessionAnswerer.AnswerWaitingWorkflowNodeWithSession(
		ctx, rootID, taskID, rowID, body, activityID, "", ""); err != nil {
		return err
	}
	return nil
}

func (s *Service) deliverWorkflowQuestionAskAnswer(ctx context.Context, rootID, sessionKey, toolCallID string, answers map[string]string) error {
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	ask, err := NewPendingAskStore(store.db).GetPendingAskByToolCall(ctx, sessionKey, toolCallID)
	if err != nil {
		return fmt.Errorf("load workflow question ask: %w", err)
	}
	if strings.TrimSpace(ask.TaskID) == "" {
		return fmt.Errorf("workflow question ask %s has no task id", ask.ID)
	}
	if _, err := PendingAskAnswerFromLiveAnswers(ask, answers); err != nil {
		return err
	}
	return deliverWorkflowQuestionAnswer(ctx, s, rootID, ask.TaskID, ask, answers, workflowQuestionUserAnswerActivityID(ask))
}
