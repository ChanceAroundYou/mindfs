package usecase

import (
	"context"
	"log"
	"maps"
	agenttypes "mindfs/server/internal/agent/types"
	"strings"

	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/session"
)

type claudeModelSource interface {
	SubagentSelector(parentToolUseID, taskID string) string
}

func (c *claudeSyntheticSubagent) noteClaudeRef(ref claudeSubagentRef) {
	if dst := c.in.ClaudeRef; dst != nil {
		if dst.ParentToolUseID == "" {
			dst.ParentToolUseID = ref.ParentToolUseID
		}
		if dst.TaskID == "" {
			dst.TaskID = ref.TaskID
		}
	}
}

func (in subagentSessionInput) childSelector(ref claudeSubagentRef) string {
	if source, ok := in.ParentRuntime.(claudeModelSource); ok {
		return strings.TrimSpace(source.SubagentSelector(ref.ParentToolUseID, ref.TaskID))
	}
	return ""
}

// 在写入 exchange 前再核对一次，避免首个增量早于工具结果时丢失模型。
func (in subagentSessionInput) resolveChildModel(ctx context.Context, child *session.Session) {
	ref := *in.ClaudeRef
	if selector := in.childSelector(ref); selector != "" && selector != child.Model {
		if err := in.Manager.UpdateModel(ctx, child, selector); err != nil {
			log.Printf("[subagent/claude] model.update.error session=%s err=%v", child.Key, err)
		} else {
			child.Model = selector
			if in.OnModelChanged != nil {
				in.OnModelChanged(child)
			}
		}
	}
}

// 旧版将父模型、档位写进 Claude 子会话。只在详情读取时从父会话的工具记录补全子代理配置，
// 不修改会话存储或可写模型选择，避免影响用户后续直接发起的对话。
func withClaudeChildModels(ctx context.Context, manager *session.Manager, child *session.Session) *session.Session {
	if child == nil || child.ParentSessionKey == "" || child.ParentToolCallID == "" || len(child.Exchanges) == 0 {
		return child
	}
	last := child.Exchanges[len(child.Exchanges)-1]
	if last.Agent != "claude" || last.Role != "agent" {
		return child
	}
	binding, err := manager.GetAgentBinding(ctx, child.Key, "claude")
	if err != nil || binding == nil || (binding.AgentSessionID != child.ParentToolCallID && !strings.HasPrefix(binding.AgentSessionID, "claude-subagent:")) {
		return child
	}
	parent, err := manager.GetAgentBinding(ctx, child.ParentSessionKey, "claude")
	if err != nil || parent == nil || parent.AgentSessionID == "" {
		return child
	}
	root := manager.Root().RootPath
	if meta, err := manager.GetMeta(ctx, child.ParentSessionKey); err == nil {
		root = firstNonEmptyString(session.RuntimeRootPath(meta), root)
	}
	selector := claude.ReadSubagentSelector(root, parent.AgentSessionID, child.ParentToolCallID)
	return childModelView(child, selector)
}

func childModelView(child *session.Session, selector string) *session.Session {
	if selector == "" {
		return child
	}
	out := *child
	out.Exchanges = append([]session.Exchange(nil), child.Exchanges...)
	out.Model = selector
	for i := range out.Exchanges {
		e := &out.Exchanges[i]
		if e.Role != "agent" || e.Agent != "claude" {
			continue
		}
		e.Model = selector
		e.ModelDisplayName = ""
		e.Effort, e.FastService = "", ""
	}
	return &out
}

// 卡片和子会话通过同一组 tool/task ID 取值。进度心跳沿用卡片已有信息，
// 不在每次工具更新时重新读取转录。
func (in subagentSessionInput) withClaudeTaskModel(update agenttypes.Event) agenttypes.Event {
	if !isClaudeParentTaskLifecycle(update) {
		return update
	}
	_, ok := in.ParentRuntime.(claudeModelSource)
	if !ok {
		return update
	}
	tool := update.Data.(agenttypes.ToolCall)
	subtype := stringMeta(tool.Meta, "subtype")
	if subtype != "task_started" && subtype != "task_notification" {
		return update
	}
	ref := claudeSubagentRefFromUpdate(update)
	if !ref.hasRef() {
		return update
	}
	selector := in.childSelector(ref)
	if selector == "" {
		return update
	}
	tool.Meta = maps.Clone(tool.Meta)
	tool.Meta["model"] = selector
	update.Data = tool
	return update
}
