package kanban

import (
	"fmt"
	"strings"
)

// WorkflowNodeSessionName 给「任务迸出来的节点会话」拼一个能区分轮次的名字。
//
// 背景：建会话时名字一直只取 TaskSessionName(task.Name, taskNumber)（“任务名 /
// #87”），同一条任务每开一轮就新建一个 worker 会话，于是会话列表里一排同名项，
// 用户分不出哪条是哪一轮。
//
// 后缀由三部分组成，都可缺省：
//   - nodeLabel：节点显示名，多节点工作流靠它区分；
//   - runMarker：重试/循环轮次的短标记（见 RunflowNodeMarker），同一条留言
//     把同一个节点又跑一遍时靠它区分；
//   - userInput：触发这一轮 Run 的用户留言，同一节点跨轮靠它区分。
//
// 留言只取第一行并截断到 limit 个字符，避免侧栏名字变成一整段话。纯函数，
// 不碰 store，便于单测。
func WorkflowNodeSessionName(base, nodeLabel, userInput string, runflowNode RunflowNode) string {
	base = strings.TrimSpace(base)
	label := strings.TrimSpace(nodeLabel)
	marker := RunflowNodeMarker(runflowNode)
	snippet := firstLineSnippet(userInput, 20)

	parts := make([]string, 0, 3)
	// base 在任务没名字时会回落到节点名；这时再拼一遍节点名就是噪音。
	if label != "" && label != base {
		parts = append(parts, label)
	}
	if marker != "" {
		parts = append(parts, marker)
	}
	if snippet != "" {
		parts = append(parts, snippet)
	}
	if len(parts) == 0 {
		return base
	}
	suffix := strings.Join(parts, " · ")
	if base == "" {
		return suffix
	}
	return base + " · " + suffix
}

// RunflowSessionName 给「一轮工作流共用的那条会话」起名。
//
// 与节点会话名同源（任务名 / #N + 这轮留言片段），但不带节点名 —— 它不属于
// 某个节点。留言为空时退回 base，保证名字永远非空。
func RunflowSessionName(base, userInput string) string {
	base = strings.TrimSpace(base)
	snippet := firstLineSnippet(userInput, 20)
	if snippet == "" {
		return base
	}
	if base == "" {
		return snippet
	}
	return base + " · " + snippet
}

// RunflowNodeMarker 给「同一条留言把同一个节点又跑一遍」一个短标记：
// 重试会建 attempt+1 的 RunflowNode（session_key 为空，per_node 策略于是又开一个
// 新会话），循环每次迭代同理 —— 这两条路径的节点名与触发留言都和首次执行
// 逐字相同，只有这个标记能把它们分开。
//
// 首次尝试（attempt<=1）与首轮迭代（iteration<=1）返回空串：普通执行的会话名
// 保持干净，不因为「第一次」多出噪音。
func RunflowNodeMarker(runflowNode RunflowNode) string {
	parts := make([]string, 0, 2)
	if runflowNode.Iteration > 1 {
		parts = append(parts, fmt.Sprintf("第%d轮", runflowNode.Iteration))
	}
	if runflowNode.Attempt > 1 {
		parts = append(parts, fmt.Sprintf("第%d次", runflowNode.Attempt))
	}
	return strings.Join(parts, " ")
}

// firstLineSnippet 取第一行、去掉首尾空白，超长时按 rune 截断并加省略号。
// 按 rune 而不是 byte，避免把中文/emoji 切坏。
func firstLineSnippet(text string, limit int) string {
	line := strings.TrimSpace(text)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" || limit <= 0 {
		return line
	}
	runes := []rune(line)
	if len(runes) <= limit {
		return line
	}
	return strings.TrimSpace(string(runes[:limit])) + "…"
}
