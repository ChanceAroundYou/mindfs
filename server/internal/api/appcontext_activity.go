package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// errNoDirectAgent 是「一个可用 Agent 都没有」的显式失败。它必须在这里出现：
// SendMessage 收到空 agent 只会在绑定层抛 "agent required"，那是实现细节，
// 用户看不出该怎么办。
var errNoDirectAgent = errors.New("没有可用的 Agent，请先在「Agent 配置」里安装并启用一个")

// RunDirectActivity 是纯对话模式（workflow_choice=disabled）的一轮：把用户
// 这句话作为普通回合发到任务的主会话，返回 Agent 的回复正文。
//
// Router 只负责这一轮的生命周期；回复内容归会话本身，不经过工作流节点。
func (s *AppContext) RunDirectActivity(ctx context.Context, task kanban.Task, body string) (string, error) {
	return s.RunDirectActivityWithAgent(ctx, task, body, "")
}

// RunDirectActivityWithAgent 与 RunDirectActivity 相同，但允许本轮显式选择
// Agent（输入栏的 AgentSelector）。空值沿用主会话既有绑定；显式选择按轮生效，
// 由 SendMessage 在回合结束时把会话绑定切到所选 Agent。
func (s *AppContext) RunDirectActivityWithAgent(ctx context.Context, task kanban.Task, body, agentOverride string) (string, error) {
	return s.RunDirectActivityWithSelection(ctx, task, body, kanban.TurnSelection{Agent: agentOverride})
}

// RunDirectActivityWithSelection 在显式 Agent 之外再允许本轮选择模型与执行档位。
// 模型为空时沿用任务默认模型；档位为空时交给 SendMessage 按 Agent 状态补默认。
func (s *AppContext) RunDirectActivityWithSelection(ctx context.Context, task kanban.Task, body string, selection kanban.TurnSelection) (string, error) {
	if strings.TrimSpace(task.ID) == "" || strings.TrimSpace(task.RootID) == "" {
		return "", errors.New("task required")
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return "", errors.New("message body required")
	}
	key, agentName, runtimeRoot, err := s.ensureDirectSession(ctx, task, selection.Agent)
	if err != nil {
		return "", err
	}
	model := strings.TrimSpace(selection.Model)
	if model == "" {
		model = s.taskModelFor(agentName)
	}
	req := workflowTurnRequest{
		RootID:          task.RootID,
		RuntimeRootPath: runtimeRoot,
		SessionKey:      key,
		SessionName:     s.sessionTitle(task.RootID, key),
		Agent:           agentName,
		Model:           model,
		Mode:            strings.TrimSpace(selection.Mode),
		Effort:          strings.TrimSpace(selection.Effort),
		FastService:     strings.TrimSpace(selection.FastService),
		Prompt:          body,
	}
	return s.runWorkflowTurn(ctx, req)
}

// pickAgent selects the Agent for a direct task turn. An explicit preference
// wins whenever that Agent is actually usable (available or at least
// installed); this is what keeps task dispatch on the configured Agent instead
// of letting agents.json order decide. Without a usable preference it falls
// back to the historical heuristic (first available, else first installed,
// else first configured), so a machine without the preferred Agent keeps
// working. Callers pass GetAllStatuses, which keeps agents.json order for
// configured agents, so ties are deterministic.
func pickAgent(statuses []agent.Status, preferred string) string {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		for _, status := range statuses {
			if strings.TrimSpace(status.Name) != preferred {
				continue
			}
			// Available 是探针刚确认过；Installed 单独也算，因为启动/探针
			// 间隙里 Available 还是 false —— 那段窗口正是任务最容易派发
			// 到列表里第一个可用 Agent 的时候。
			if status.Available || status.Installed {
				return preferred
			}
			break
		}
	}
	var installed string
	var first string
	for _, status := range statuses {
		name := strings.TrimSpace(status.Name)
		if name == "" {
			continue
		}
		if first == "" {
			first = name
		}
		if status.Available {
			return name
		}
		if installed == "" && status.Installed {
			installed = name
		}
	}
	if installed != "" {
		return installed
	}
	return first
}

func (s *AppContext) defaultAgent() string {
	prober := s.GetProber()
	if prober == nil {
		return ""
	}
	return pickAgent(prober.GetAllStatuses(), s.TaskAgent)
}

// agentUsable 判断用户显式选择的 Agent 是否可用：pickAgent 返回同一个名字，
// 说明配置里存在且已安装（或探针确认可用）。不可用时调用方必须显式失败，
// 不能静默落到别的 Agent 上。
func (s *AppContext) agentUsable(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	prober := s.GetProber()
	if prober == nil {
		return false
	}
	return pickAgent(prober.GetAllStatuses(), name) == name
}

// taskModelFor 只给「与任务默认 Agent 一致」的会话套默认模型；别的 Agent 的
// 会话（例如修复前建好的 codex 主会话）拿自己的模型，否则会把 claude 的模型名
// 发到不认它的 Agent 上，发送边界直接失败。
func (s *AppContext) taskModelFor(agentName string) string {
	agentName = strings.TrimSpace(agentName)
	if agentName == "" || agentName != strings.TrimSpace(s.TaskAgent) {
		return ""
	}
	return strings.TrimSpace(s.TaskModel)
}

// ensureDirectSession 复用任务主会话；没有（或已失效）就建一个普通 chat 会话
// 并记回任务。返回这一轮要用的 Agent：显式选择优先；否则已有会话沿用会话自己的
// Agent（换 Agent 会丢上下文连续性），新会话才按默认值选。
//
// 会话建不出来时这一轮显式失败，绝不静默吞掉用户的留言。
func (s *AppContext) ensureDirectSession(ctx context.Context, task kanban.Task, agentOverride string) (string, string, string, error) {
	override := strings.TrimSpace(agentOverride)
	if override != "" && !s.agentUsable(override) {
		return "", "", "", fmt.Errorf("Agent %q 不可用，请先在「Agent 配置」里安装并启用", override)
	}
	uc := &usecase.Service{Registry: s}
	runtimeRoot := strings.TrimSpace(task.WorktreePath)
	// 最近一轮 workflow 的节点会话优先：节点各自绑着工作目录，续聊回到主会话
	// 会同时丢掉上下文和 worktree。显式选择 Agent 时尊重显式选择，不劫持。
	if override == "" && s.Kanban != nil {
		if workerKey, workerRoot, ok, werr := s.Kanban.LatestWorkflowWorkerSession(ctx, task.RootID, task.ID); werr == nil && ok {
			if existing, _, gerr := uc.GetSession(ctx, usecase.GetSessionInput{RootID: task.RootID, Key: workerKey}); gerr == nil && existing != nil {
				agentName := strings.TrimSpace(session.InferAgentFromSession(existing))
				if agentName == "" {
					agentName = s.defaultAgent()
				}
				if agentName != "" {
					if workerRoot == "" {
						workerRoot = runtimeRoot
					}
					return workerKey, agentName, workerRoot, nil
				}
			}
		}
	}
	key := strings.TrimSpace(task.MainSessionKey)
	if key != "" {
		if existing, _, err := uc.GetSession(ctx, usecase.GetSessionInput{RootID: task.RootID, Key: key}); err == nil && existing != nil {
			agentName := strings.TrimSpace(session.InferAgentFromSession(existing))
			if override != "" {
				agentName = override
			}
			if agentName == "" {
				// 旧任务的主会话可能是这次修复前建的（没有 Agent 记录）；
				// 补一个默认值，而不是让它永远发不出去。
				agentName = s.defaultAgent()
			}
			if agentName == "" {
				return "", "", "", errNoDirectAgent
			}
			return key, agentName, runtimeRoot, nil
		}
	}
	agentName := override
	if agentName == "" {
		agentName = s.defaultAgent()
	}
	if agentName == "" {
		return "", "", "", errNoDirectAgent
	}
	name := strings.TrimSpace(task.Name)
	if name == "" {
		name = kanban.TaskSessionName("", task.TaskNumber)
	}
	created, err := uc.CreateSession(ctx, usecase.CreateSessionInput{
		RootID: task.RootID,
		Input: session.CreateInput{
			Type:   session.TypeChat,
			Agent:  agentName,
			Model:  s.taskModelFor(agentName),
			Name:   name,
			TaskID: task.ID,
		},
	})
	if err != nil {
		return "", "", "", err
	}
	s.BroadcastSessionMetaUpdated(task.RootID, created)
	s.BroadcastSessionCreated(task.RootID, created)
	if err := s.Kanban.SetTaskMainSessionKey(ctx, task.RootID, task.ID, created.Key); err != nil {
		return "", "", "", err
	}
	return created.Key, agentName, runtimeRoot, nil
}
