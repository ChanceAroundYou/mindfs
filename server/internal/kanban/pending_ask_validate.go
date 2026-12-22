package kanban

import (
	"fmt"
	"strings"
)

// ValidatePendingAskQuestions 校验原始问题与选项。字段 ID 必须稳定且非空，
// 选项 ID 在单个问题内唯一；没有选项的问题必须允许自由输入。
func ValidatePendingAskQuestions(questions []PendingAskQuestion) error {
	if len(questions) == 0 {
		return pendingAskQuestionErr("at least one question is required")
	}
	seenQuestions := make(map[string]bool, len(questions))
	for i, q := range questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			return pendingAskQuestionErr("question %d: id is required", i)
		}
		if seenQuestions[id] {
			return pendingAskQuestionErr("question %q: duplicate id", id)
		}
		seenQuestions[id] = true
		if strings.TrimSpace(q.Question) == "" {
			return pendingAskQuestionErr("question %q: text is required", id)
		}
		if len(q.Options) == 0 && !q.AllowFreeText {
			return pendingAskQuestionErr("question %q: options or free text required", id)
		}
		seenOptions := make(map[string]bool, len(q.Options))
		for j, opt := range q.Options {
			optID := strings.TrimSpace(opt.ID)
			if optID == "" {
				return pendingAskQuestionErr("question %q option %d: id is required", id, j)
			}
			if seenOptions[optID] {
				return pendingAskQuestionErr("question %q option %q: duplicate id", id, optID)
			}
			seenOptions[optID] = true
			if strings.TrimSpace(opt.Label) == "" {
				return pendingAskQuestionErr("question %q option %q: label is required", id, optID)
			}
		}
	}
	return nil
}

// ValidatePendingAskAnswer 校验回答是否只引用原问题/选项 ID，并检查单选、
// 多选与自由输入约束。每个问题都必须恰好有一个答案。
func ValidatePendingAskAnswer(questions []PendingAskQuestion, answer PendingAskAnswer) error {
	if err := ValidatePendingAskQuestions(questions); err != nil {
		return err
	}
	if len(answer.Values) == 0 {
		return pendingAskAnswerErr("answers are required")
	}
	known := make(map[string]PendingAskQuestion, len(questions))
	for _, q := range questions {
		known[strings.TrimSpace(q.ID)] = q
	}
	for key := range answer.Values {
		if _, ok := known[key]; !ok {
			return pendingAskAnswerErr("unknown question %q", key)
		}
	}
	for _, q := range questions {
		id := strings.TrimSpace(q.ID)
		val, ok := answer.Values[id]
		if !ok {
			return pendingAskAnswerErr("question %q: answer missing", id)
		}
		optionIDs := make(map[string]bool, len(q.Options))
		for _, opt := range q.Options {
			optionIDs[strings.TrimSpace(opt.ID)] = true
		}
		seenSelected := make(map[string]bool, len(val.Selected))
		for _, selected := range val.Selected {
			sel := strings.TrimSpace(selected)
			if sel == "" || sel != selected {
				return pendingAskAnswerErr("question %q: option id must not be blank or padded", id)
			}
			if seenSelected[sel] {
				return pendingAskAnswerErr("question %q: duplicate option %q", id, sel)
			}
			if !optionIDs[sel] {
				return pendingAskAnswerErr("question %q: unknown option %q", id, sel)
			}
			seenSelected[sel] = true
		}
		if !q.MultiSelect && len(seenSelected) > 1 {
			return pendingAskAnswerErr("question %q: single select accepts one option", id)
		}
		text := strings.TrimSpace(val.FreeText)
		if val.FreeText != "" && text == "" {
			return pendingAskAnswerErr("question %q: free text is blank", id)
		}
		if text != "" && !q.AllowFreeText {
			return pendingAskAnswerErr("question %q: free text is not allowed", id)
		}
		if len(seenSelected) == 0 && text == "" {
			return pendingAskAnswerErr("question %q: answer is required", id)
		}
	}
	return nil
}

func validatePendingAskCreate(in PendingAskCreate) error {
	switch in.Source {
	case PendingAskSourceNode, PendingAskSourceRouter, PendingAskSourceWorkflowGate,
		PendingAskSourceActionGate, PendingAskSourceSession:
	default:
		return fmt.Errorf("%w: invalid source %q", ErrPendingAskInvalid, in.Source)
	}
	switch in.Kind {
	case PendingAskKindQuestion, PendingAskKindApproval:
	default:
		return fmt.Errorf("%w: invalid kind %q", ErrPendingAskInvalid, in.Kind)
	}
	hasAction := strings.TrimSpace(in.ActionKind) != "" ||
		len(in.ActionTarget) > 0 || len(in.ActionPayload) > 0 || len(in.ActionPrecondition) > 0 ||
		strings.TrimSpace(in.ActionSummary) != "" || strings.TrimSpace(in.ActionReason) != ""
	if in.Kind == PendingAskKindQuestion {
		switch in.Source {
		case PendingAskSourceNode, PendingAskSourceRouter, PendingAskSourceSession:
		default:
			return fmt.Errorf("%w: source %q cannot carry questions", ErrPendingAskInvalid, in.Source)
		}
		if hasAction {
			return fmt.Errorf("%w: question must not carry action fields", ErrPendingAskInvalid)
		}
		if err := ValidatePendingAskQuestions(in.Questions); err != nil {
			return err
		}
		switch in.Source {
		case PendingAskSourceNode:
			if in.TaskID == "" || in.NodeID == "" || in.SessionKey == "" || in.ToolCallID == "" {
				return fmt.Errorf("%w: node question requires task, node, session and tool call", ErrPendingAskInvalid)
			}
		case PendingAskSourceRouter:
			if in.TaskID == "" {
				return fmt.Errorf("%w: router question requires task", ErrPendingAskInvalid)
			}
		case PendingAskSourceSession:
			if in.SessionKey == "" {
				return fmt.Errorf("%w: session question requires session key", ErrPendingAskInvalid)
			}
		}
		return nil
	}

	switch in.Source {
	case PendingAskSourceWorkflowGate, PendingAskSourceActionGate, PendingAskSourceSession:
	default:
		return fmt.Errorf("%w: source %q cannot carry approvals", ErrPendingAskInvalid, in.Source)
	}
	if len(in.Questions) > 0 {
		return fmt.Errorf("%w: approval must not carry questions", ErrPendingAskInvalid)
	}
	if strings.TrimSpace(in.ActionKind) == "" {
		return fmt.Errorf("%w: approval requires action kind", ErrPendingAskInvalid)
	}
	if in.UserID == "" {
		return fmt.Errorf("%w: approval requires user identity", ErrPendingAskInvalid)
	}
	switch in.Source {
	case PendingAskSourceWorkflowGate:
		if in.TaskID == "" || in.RunflowID == "" || in.NodeID == "" {
			return fmt.Errorf("%w: workflow gate approval requires task, runflow and node", ErrPendingAskInvalid)
		}
	case PendingAskSourceActionGate:
		if in.TaskID == "" && in.SessionKey == "" && in.RootID == "" {
			return fmt.Errorf("%w: action gate approval requires task, session or root owner", ErrPendingAskInvalid)
		}
	case PendingAskSourceSession:
		if in.SessionKey == "" {
			return fmt.Errorf("%w: session approval requires session key", ErrPendingAskInvalid)
		}
	}
	return nil
}

func normalizePendingAskQuestions(in []PendingAskQuestion) []PendingAskQuestion {
	if len(in) == 0 {
		return nil
	}
	out := make([]PendingAskQuestion, len(in))
	for i, q := range in {
		out[i] = q
		out[i].ID = strings.TrimSpace(q.ID)
		if q.Options != nil {
			out[i].Options = make([]PendingAskOption, len(q.Options))
			for j, opt := range q.Options {
				out[i].Options[j] = opt
				out[i].Options[j].ID = strings.TrimSpace(opt.ID)
			}
		}
	}
	return out
}

func pendingAskQuestionErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPendingAskQuestionInvalid, fmt.Sprintf(format, args...))
}

func pendingAskAnswerErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPendingAskAnswerInvalid, fmt.Sprintf(format, args...))
}
