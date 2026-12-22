package kanban

import (
	"encoding/json"
	"fmt"
)

// pendingAskDecisionReplay 判定同一 decision_id 的重复创建：请求一致时幂等
// 返回已有行（终态也不重置、不再次执行）；动作/目标/载荷/前提/身份任一不同
// 则冲突，旧行与 decision 关联保持不变。
func pendingAskDecisionReplay(existing PendingAsk, in PendingAskCreate) (PendingAsk, error) {
	if existing.DecisionID != in.DecisionID || !pendingAskCreateMatches(existing, in) {
		return PendingAsk{}, fmt.Errorf("%w: decision %q belongs to a different pending ask",
			ErrPendingAskDecisionConflict, in.DecisionID)
	}
	return existing, nil
}

func pendingAskCreateMatches(a PendingAsk, in PendingAskCreate) bool {
	return a.TaskID == in.TaskID &&
		a.RunflowID == in.RunflowID &&
		a.NodeID == in.NodeID &&
		a.Source == in.Source &&
		a.Kind == in.Kind &&
		a.SessionKey == in.SessionKey &&
		a.ToolCallID == in.ToolCallID &&
		a.UserID == in.UserID &&
		a.OriginNode == in.OriginNode &&
		a.RootID == in.RootID &&
		a.CallerRole == in.CallerRole &&
		a.CallerAgent == in.CallerAgent &&
		a.CallerOrigin == in.CallerOrigin &&
		a.ActionKind == in.ActionKind &&
		a.ActionSummary == in.ActionSummary &&
		a.ActionReason == in.ActionReason &&
		pendingAskMapEqual(a.ActionTarget, in.ActionTarget) &&
		pendingAskMapEqual(a.ActionPayload, in.ActionPayload) &&
		pendingAskMapEqual(a.ActionPrecondition, in.ActionPrecondition) &&
		pendingAskQuestionsEqual(a.Questions, in.Questions) &&
		pendingAskScopeEqual(a.AuthorizedScope, in.AuthorizedScope)
}

func pendingAskMapEqual(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return pendingAskCanonicalJSONEqual(a, b)
}

func pendingAskQuestionsEqual(a, b []PendingAskQuestion) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return pendingAskCanonicalJSONEqual(a, b)
}

func pendingAskScopeEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// pendingAskCanonicalJSONEqual 按存储后的 JSON 语义比较，避免 int/float64
// 与 map 键序差异造成同请求重放被误判为冲突。
func pendingAskCanonicalJSONEqual(a, b any) bool {
	aj, ok := pendingAskCanonicalJSON(a)
	if !ok {
		return false
	}
	bj, ok := pendingAskCanonicalJSON(b)
	return ok && aj == bj
}

func pendingAskCanonicalJSON(value any) (string, bool) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", false
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return "", false
	}
	raw, err = json.Marshal(normalized)
	if err != nil {
		return "", false
	}
	return string(raw), true
}
