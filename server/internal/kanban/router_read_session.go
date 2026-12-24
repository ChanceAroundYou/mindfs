package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Router 读会话转录（2026-11-19 用户裁定）：
//
//	「给 router 专门设置一个工具，他有全部读取的权力，但是一般只能读取到最后一个
//	 文本，可以通过 offset 读到前面」
//
// 动机是 #86：节点的结果写在会话转录里，而 Run 投影可能是一片空白（重启把 running
// 标成 unknown，投影只在终态写）。Router 唯一的读工具 inspect_run 只能看投影，
// 于是只能反复问用户「请先结算 Run」。
//
// 边界（不因为「全部读取」就放开）：
//   - 只能读本任务的会话，白名单来自 TaskRelatedSessionKeys（主会话 + 节点会话 +
//     Run 共享会话 + 活动会话 + 子会话）；
//   - 只返回文本块，工具调用/推理内容不进 Router 的上下文；
//   - 单块与整次读取都有字节上限，翻页由 offset 承担。

const (
	routerReadSessionBlockMaxBytes = 8000
	routerReadSessionTotalMaxBytes = 16000
	routerReadSessionMaxLimit      = 5
)

// RouterTranscriptBlock 是 Router 能看到的最小会话块：只要类型与正文。
type RouterTranscriptBlock struct {
	Type string
	Text string
}

// RouterTranscriptReader 按 root + session key 读一个会话的全部块。
// 由 api 层用 session.Manager 实现；nil 时 router_read_node_session 显式报错。
type RouterTranscriptReader interface {
	ReadSessionBlocks(ctx context.Context, rootID, sessionKey string) ([]RouterTranscriptBlock, error)
}

type RouterToolCallBlock struct {
	TurnID string
	CallID string
	Title  string
	Status string
	Kind   string
	Paths  []string
	// Body 是工具入参的原始 JSON（api 层从块 Meta["input"] 透出）。会话型工具
	// （router_message_user / router_answer_ask）的正文只在这里：task_activities
	// 退役后，回复与问答的持久载体是块流本身。读取方按需解析，不解析不影响
	// 其余字段。
	Body string
}

type RouterToolCallReplayReader interface {
	ReadCompletedToolCalls(ctx context.Context, rootID, sessionKey string) ([]RouterToolCallBlock, error)
}

func (s *Service) SetRouterToolCallReplayReader(reader RouterToolCallReplayReader) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.routerToolCallReplay = reader
	s.mu.Unlock()
}

func (s *Service) routerToolCallReplayReader() RouterToolCallReplayReader {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routerToolCallReplay
}

// SetRouterTranscriptReader 挂上 Router 读会话的端口。装配期调一次。
func (s *Service) SetRouterTranscriptReader(reader RouterTranscriptReader) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.routerTranscripts = reader
	s.mu.Unlock()
}

func (s *Service) routerTranscriptReader() RouterTranscriptReader {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routerTranscripts
}

func (e *routerToolEnv) readSessionTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_read_node_session",
		Object: RouterToolNode,
		Action: "read_node_session",
		Description: "只读：读本任务某个会话的文本。默认只给最后一段文本，用 offset 往前翻" +
			"（offset=1 是倒数第二段），limit 最多 5 段。单块超过 8000 字节会在末尾截断并返回" +
			" next_char_offset 与 truncated=true；续读同一块用同一 offset + char_offset=next_char_offset" +
			"（此时只返回这一块）。只能读本任务的会话；不返回工具调用与推理内容。",
		Class: RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"session_key": map[string]any{"type": "string", "description": "可选；缺省用本任务最近一次节点执行的会话"},
			"node_id":     map[string]any{"type": "string", "description": "可选；读**这个节点**最新一次尝试的会话。多条并行 lane 时必须用它点名 —— 缺省只给「最近一个」，分不出是哪条"},
			"offset":      map[string]any{"type": "integer", "minimum": 0, "description": "从最新一段往前数几段，默认 0"},
			"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": routerReadSessionMaxLimit},
			"char_offset": map[string]any{"type": "integer", "minimum": 0, "description": "块内字符偏移；续读被截断的长块时设为上次返回的 next_char_offset，配合 offset 使用"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				SessionKey string `json:"session_key"`
				NodeID     string `json:"node_id"`
				Offset     int    `json:"offset"`
				Limit      int    `json:"limit"`
				CharOffset int    `json:"char_offset"`
			}
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &args); err != nil {
					return "", fmt.Errorf("invalid arguments: %w", err)
				}
			}
			// node_id 比 session_key 更具体：两个都给了以它为准。
			key := strings.TrimSpace(args.SessionKey)
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID != "" {
				resolved, err := e.nodeReadSessionKey(ctx, nodeID)
				if err != nil {
					return "", err
				}
				key = resolved
			}
			return e.readSession(ctx, key, nodeID, args.Offset, args.Limit, args.CharOffset)
		},
	}
}

// readSession 读会话最近的文本块。offset 从最新一段往前数，返回按从新到旧排列，
// 每块带上自己的 offset —— 模型据此继续往前翻。
func (e *routerToolEnv) readSession(ctx context.Context, sessionKey, nodeID string, offset, limit, charOffset int) (string, error) {
	if e.readBoundary != nil {
		// 配置了只读边界时，会话读取同样要求授权与适配器能力已验证；未配置边界的旧
		// 任务白名单路径保持原语义（读取仍限定在本任务关联会话内）。
		if _, err := e.readBoundary.authorize(e.brief); err != nil {
			return "", err
		}
	}
	if e.transcripts == nil {
		return "", errors.New("session reader not configured")
	}
	if e.store == nil {
		return "", errors.New("task store unavailable")
	}
	if e.brief == nil || strings.TrimSpace(e.brief.Task.ID) == "" {
		return "", errors.New("no task for this turn")
	}
	taskID := e.brief.Task.ID
	allowed, err := e.store.TaskRelatedSessionKeys(ctx, taskID)
	if err != nil {
		return "", fmt.Errorf("list task sessions: %w", err)
	}
	if sessionKey == "" {
		if sessionKey, err = e.defaultReadSessionKey(ctx, taskID); err != nil {
			return "", err
		}
	}
	if !containsStringValue(allowed, sessionKey) {
		return "", fmt.Errorf("session %s is not a session of this task", sessionKey)
	}
	blocks, err := e.transcripts.ReadSessionBlocks(ctx, e.brief.Task.RootID, sessionKey)
	if err != nil {
		return "", fmt.Errorf("read session %s: %w", sessionKey, err)
	}
	texts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Type != "text" || strings.TrimSpace(block.Text) == "" {
			continue
		}
		texts = append(texts, block.Text)
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 1
	}
	if limit > routerReadSessionMaxLimit {
		limit = routerReadSessionMaxLimit
	}
	if charOffset < 0 {
		charOffset = 0
	}
	payload := make([]map[string]any, 0, limit)
	total := 0
	for back := offset; back < len(texts) && len(payload) < limit; back++ {
		index := len(texts) - 1 - back
		full := texts[index]
		totalChars := len([]rune(full))
		start := 0
		if back == offset && charOffset > 0 {
			if charOffset > totalChars {
				return "", fmt.Errorf("char_offset %d out of range for block offset=%d (total_chars=%d)", charOffset, back, totalChars)
			}
			start = charOffset
		}
		text, next, truncated := sliceRouterRunesWithinBytes(full, start, routerReadSessionBlockMaxBytes)
		if len(payload) > 0 && total+len(text) > routerReadSessionTotalMaxBytes {
			break
		}
		entry := map[string]any{
			"offset":      back,
			"text":        text,
			"truncated":   truncated,
			"total_chars": totalChars,
		}
		if truncated {
			entry["next_char_offset"] = next
		}
		payload = append(payload, entry)
		total += len(text)
		if charOffset > 0 {
			break
		}
	}
	raw, err := json.Marshal(map[string]any{
		"session_key": sessionKey,
		// 回显点名的是哪个节点：多条并行 lane 时，Router 必须能确认自己读的是
		// 它以为的那一条，而不是「最近一条」。
		"node_id":     nodeID,
		"text_blocks": len(texts),
		"offset":      offset,
		"blocks":      payload,
		"progress":    e.sessionProgress(ctx, sessionKey),
	})
	if err != nil {
		return "", err
	}
	// 本回合确实读过会话：置 brief 的证据标记，校验层据此放行进度断言与
	// unknown 重试（回调环失败时不放行——读到是读到，读不到不能冒充）。
	e.brief.TranscriptEvidence = true
	return string(raw), nil
}

// sliceRouterRunesWithinBytes 从 start 字符起取出一段不超过 maxBytes 字节的文本，
// 返回文本、下一段的起始字符偏移、以及尾部是否被截断（截断时末尾补 "…"）。
func sliceRouterRunesWithinBytes(text string, start, maxBytes int) (string, int, bool) {
	runes := []rune(text)
	if start < 0 {
		start = 0
	}
	if start >= len(runes) {
		return "", start, false
	}
	if maxBytes <= 0 {
		maxBytes = routerReadSessionBlockMaxBytes
	}
	limit := maxBytes - len("…")
	if limit < 0 {
		limit = 0
	}
	total, end := 0, start
	for end < len(runes) {
		n := len(string(runes[end]))
		if total+n > limit {
			break
		}
		total += n
		end++
	}
	if end >= len(runes) {
		return string(runes[start:]), end, false
	}
	if end == start {
		end = start + 1
	}
	return string(runes[start:end]) + "…", end, true
}

// routerSessionProgress 是 Router 的进展视图：有工具调用/有输出才算「在推进」。
// 读取失败会带 error，不能伪装成「没有进展」。
// Calls 是最近若干次工具调用的摘要（名称+状态+路径），无最终回复时 Router
// 靠它分辨 worker 在推进、卡在哪一步还是没动静；计数仍用 ToolCalls 全量。
type routerSessionProgress struct {
	ToolCalls    int      `json:"tool_calls"`
	Calls        []string `json:"calls,omitempty"`
	LatestTitle  string   `json:"latest_title,omitempty"`
	LastOutputAt string   `json:"last_output_at,omitempty"`
	HasProgress  bool     `json:"has_progress"`
	Error        string   `json:"error,omitempty"`
}

// routerProgressCallLimit 是进度摘要保留的最近调用条数；更早的只进计数。
const routerProgressCallLimit = 5

func (e *routerToolEnv) sessionProgress(ctx context.Context, sessionKey string) routerSessionProgress {
	var progress routerSessionProgress
	if e.store != nil {
		stamp, err := e.store.RouterSessionLastOutputAt(ctx, sessionKey)
		if err != nil {
			progress.appendError("读取输出水位失败：" + err.Error())
		} else {
			progress.LastOutputAt = stamp
		}
	}
	if e.toolReplay != nil && e.brief != nil {
		calls, err := e.toolReplay.ReadCompletedToolCalls(ctx, e.brief.Task.RootID, sessionKey)
		if err != nil {
			progress.appendError("读取工具调用失败：" + err.Error())
		} else {
			progress.ToolCalls = len(calls)
			progress.Calls, progress.LatestTitle = recentCallSummaries(calls, routerProgressCallLimit)
		}
	}
	progress.HasProgress = progress.ToolCalls > 0 || progress.LastOutputAt != ""
	return progress
}

// recentCallSummaries 把最近 limit 次工具调用压成「名称 状态 路径」摘要。
func recentCallSummaries(calls []RouterToolCallBlock, limit int) ([]string, string) {
	if len(calls) == 0 || limit <= 0 {
		return nil, ""
	}
	start := len(calls) - limit
	if start < 0 {
		start = 0
	}
	out := make([]string, 0, len(calls)-start)
	for _, call := range calls[start:] {
		summary := strings.TrimSpace(call.Title)
		if status := strings.TrimSpace(call.Status); status != "" {
			summary += " " + status
		}
		if len(call.Paths) > 0 {
			summary += " " + strings.Join(call.Paths, ",")
		}
		out = append(out, summary)
	}
	return out, strings.TrimSpace(calls[len(calls)-1].Title)
}

func (p *routerSessionProgress) appendError(message string) {
	if p.Error != "" {
		p.Error += "；"
	}
	p.Error += message
}

// RouterSessionLastOutputAt 返回会话最近一次输出水位。节点运行和任务活动
// 两个来源都看，取较新的一条；没有水位时返回空串（不是错误）。
func (s *TaskStore) RouterSessionLastOutputAt(ctx context.Context, sessionKey string) (string, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return "", nil
	}
	var stamp string
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE((
	SELECT stamp FROM (
		SELECT last_output_at AS stamp FROM runflow_nodes
		WHERE session_key = ? AND last_output_at != ''
		UNION ALL
		SELECT last_output_at AS stamp FROM task_activities
		WHERE session_key = ? AND last_output_at != ''
	) ORDER BY julianday(stamp) DESC LIMIT 1
), '')`, sessionKey, sessionKey).Scan(&stamp)
	return strings.TrimSpace(stamp), err
}

// defaultReadSessionKey 缺省读「本任务最近一次节点执行的会话」：节点结果就写在
// 那里，而任务主会话是用户自己看得见的那条。两者都没有时如实报错。
// nodeReadSessionKey 把图内节点 ID 解析成它最新一次尝试的会话键。
//
// 为什么要有：监管块刻意不带会话键（事件 payload 的既有约束是「不泄漏 session」），
// 所以 Router 手上没有键可传。缺省路径只给「本任务最近一次节点执行的会话」——
// 三条并行 lane 里分不出是哪条，于是「读 unknown 那个节点」这条正路走不通。
// 让 Router 点名节点、由服务端解析，既保住不泄漏键，又能指到具体某条。
func (e *routerToolEnv) nodeReadSessionKey(ctx context.Context, nodeID string) (string, error) {
	if e.store == nil {
		return "", errors.New("task store unavailable")
	}
	if e.brief == nil || strings.TrimSpace(e.brief.Task.ID) == "" {
		return "", errors.New("no task for this turn")
	}
	taskID := e.brief.Task.ID
	run, err := e.store.RunflowForTask(ctx, taskID)
	if err != nil || run == nil {
		return "", fmt.Errorf("node %s: the task has no current run", nodeID)
	}
	runflowNodes, err := e.store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return "", fmt.Errorf("list node runs: %w", err)
	}
	best, bestAt := "", time.Time{}
	for _, runflowNode := range runflowNodes {
		if runflowNode.NodeID != nodeID {
			continue
		}
		if strings.TrimSpace(runflowNode.SessionKey) == "" {
			continue
		}
		if best == "" || runflowNode.StartedAt.After(bestAt) {
			best, bestAt = runflowNode.SessionKey, runflowNode.StartedAt
		}
	}
	if best == "" {
		return "", fmt.Errorf("node %s has no session of its own yet (it may still be queued)", nodeID)
	}
	return best, nil
}

func (e *routerToolEnv) defaultReadSessionKey(ctx context.Context, taskID string) (string, error) {
	task, err := e.store.GetTask(ctx, taskID)
	if err != nil {
		return "", fmt.Errorf("load task: %w", err)
	}
	if run, err := e.store.RunflowForTask(ctx, taskID); err == nil && run != nil {
		if runflowNodes, err := e.store.ListRunflowNodes(ctx, run.ID); err == nil {
			best, bestAt := "", time.Time{}
			for _, runflowNode := range runflowNodes {
				key := strings.TrimSpace(runflowNode.SessionKey)
				if key == "" {
					continue
				}
				if best == "" || runflowNode.StartedAt.After(bestAt) {
					best, bestAt = key, runflowNode.StartedAt
				}
			}
			if best != "" {
				return best, nil
			}
		}
	}
	if key := strings.TrimSpace(task.MainSessionKey); key != "" {
		return key, nil
	}
	return "", errors.New("task has no session to read")
}

func containsStringValue(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
