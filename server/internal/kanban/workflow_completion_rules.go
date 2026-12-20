package kanban

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// 完成契约的逐条求值规则。每条规则只回答一个可以重算的问题，并且只取每个
// 节点**最新一次 attempt** —— 历史 attempt 是证据，不是现状；用「曾经成功过」
// 判定收尾会让重试失败的节点蒙混过关。
//
// 工作区根的解析与路径落点在 workflow_completion_paths.go。
func evaluateCompletionRequirement(ctx context.Context, s *Service, store *TaskStore, task Task, run *Runflow, rows []RunflowNode, rowsErr error, req CompletionRequirement) CompletionItemStatus {
	item := CompletionItemStatus{ID: req.ID, Label: req.Label, Kind: req.Kind, NodeID: strings.TrimSpace(req.NodeID)}
	if item.Label == "" {
		item.Label = req.ID
	}
	switch req.Kind {
	case CompletionKindNodeDone:
		evaluateNodeDone(&item, rows, rowsErr, req)
	case CompletionKindGateApproved:
		evaluateGateApproved(&item, rows, rowsErr, req)
	case CompletionKindAllNodesTerminal:
		evaluateAllNodesTerminal(&item, run, rows, rowsErr)
	case CompletionKindFileExists:
		evaluateFileExists(ctx, &item, s, store, task, req, rows, rowsErr)
	default:
		item.Detail = "未知的证据类型：" + strings.TrimSpace(req.Kind)
	}
	return item
}

func evaluateNodeDone(item *CompletionItemStatus, rows []RunflowNode, rowsErr error, req CompletionRequirement) {
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" {
		item.Detail = "证据没有指定节点"
		return
	}
	if rowsErr != nil {
		item.Detail = "读取节点运行失败：" + rowsErr.Error()
		return
	}
	latest, ok := completionNodeEvidenceRun(rows, nodeID)
	if !ok {
		item.Detail = fmt.Sprintf("节点 %s 还没有任何一次尝试", nodeID)
		return
	}
	if latest.Status != RunflowNodeSuccess {
		item.Detail = fmt.Sprintf("节点 %s 最新一次尝试是 %s，不是成功", nodeID, latest.Status)
		return
	}
	outcome, _ := latest.Output["outcome"].(string)
	if strings.TrimSpace(outcome) != "done" {
		item.Detail = fmt.Sprintf("节点 %s 的结论不是 done（%s）", nodeID, strings.TrimSpace(outcome))
		return
	}
	// 结果转换器读不懂模型输出时会兜底出一个 done。那是「没能核对」，不算证据。
	// 此前这条只标 needs_user 等人确认；确认没有生产入口，任务只会反复 park。
	// 现在它就是普通缺口：驳回，Router 读会话判清后用 router_reconcile_node 定论。
	if unverified, _ := latest.Output["unverified"].(bool); unverified {
		item.Detail = fmt.Sprintf("节点 %s 的结论是转换器兜底的 done（没有核对过实际产出）；"+
			"读它的会话判清活干没干完，再用 router_reconcile_node 定论", nodeID)
		return
	}
	var missing []string
	for _, key := range req.Keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if !completionOutputHasValue(latest.Output, key) {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		item.Detail = fmt.Sprintf("节点 %s 的输出缺少：%s", nodeID, strings.Join(missing, "、"))
		return
	}
	item.Pass = true
	item.Detail = fmt.Sprintf("节点 %s 最新一次尝试成功，输出齐全", nodeID)
}

func evaluateGateApproved(item *CompletionItemStatus, rows []RunflowNode, rowsErr error, req CompletionRequirement) {
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" {
		item.Detail = "证据没有指定审批节点"
		return
	}
	if rowsErr != nil {
		item.Detail = "读取节点运行失败：" + rowsErr.Error()
		return
	}
	latest, ok := completionNodeEvidenceRun(rows, nodeID)
	if !ok {
		item.Detail = fmt.Sprintf("审批节点 %s 还没有任何一次尝试", nodeID)
		return
	}
	if latest.Status != RunflowNodeSuccess {
		item.Detail = fmt.Sprintf("审批节点 %s 的状态是 %s，不是已批准", nodeID, latest.Status)
		return
	}
	want := strings.TrimSpace(req.Decision)
	if want == "" {
		want = "approve"
	}
	got, _ := latest.Output["decision"].(string)
	if strings.TrimSpace(got) != want {
		item.Detail = fmt.Sprintf("审批节点 %s 的决定是 %q，期望 %q", nodeID, strings.TrimSpace(got), want)
		return
	}
	item.Pass = true
	item.Detail = fmt.Sprintf("审批节点 %s 已给出 %s", nodeID, want)
}

func evaluateAllNodesTerminal(item *CompletionItemStatus, run *Runflow, rows []RunflowNode, rowsErr error) {
	if rowsErr != nil {
		item.Detail = "读取节点运行失败：" + rowsErr.Error()
		return
	}
	if run == nil {
		item.Detail = "没有工作流运行"
		return
	}
	if runflowHasOpenNodes(run, rows) {
		item.Detail = "还有节点没有收尾"
		return
	}
	var pending []string
	for _, node := range run.Graph.Nodes {
		if completionNodeSettled(run, rows, node.ID) {
			continue
		}
		pending = append(pending, node.ID)
	}
	if len(pending) > 0 {
		item.Detail = "这些节点还没有结论：" + strings.Join(pending, "、")
		return
	}
	item.Pass = true
	item.Detail = "全部节点都已收尾"
}

// completionNodeSettled 先看投影，投影落后时用该节点最新一行兜底（只认
// success/skipped —— cancelled/failed 是被中止的证据，不是完成）。
func completionNodeSettled(run *Runflow, rows []RunflowNode, nodeID string) bool {
	switch run.NodeStates[nodeID] {
	case RunflowNodeSuccess, RunflowNodeSkipped:
		return true
	}
	latest, ok := completionNodeEvidenceRun(rows, nodeID)
	if !ok {
		return false
	}
	return latest.Status == RunflowNodeSuccess || latest.Status == RunflowNodeSkipped
}

// completionNodeHasConclusion 是「这一轮对节点已有说法」：成功、跳过、失败、
// 结果未落定、被中止都算；只有 running/pending/queued/waiting_user 才叫没收尾。
func completionNodeHasConclusion(run *Runflow, rows []RunflowNode, nodeID string) bool {
	if completionNodeSettled(run, rows, nodeID) {
		return true
	}
	latest, ok := completionNodeEvidenceRun(rows, nodeID)
	if !ok {
		return false
	}
	switch latest.Status {
	case RunflowNodeFail, RunflowNodeUnknown, RunflowNodeCancelled:
		return true
	}
	return false
}

// completionItemsPassed 汇总条目是否全部通过。
//
// 此前这里还回一个 needsUser（「没有硬失败、只差人确认」），调用方据此把任务停到
// waiting_user 等确认。那一档已砍（2026-12-17 用户裁定）：机器判不了的缺口就是
// 普通缺口，照常驳回并发 completion_blocked，由 Router 读会话定论。
func completionItemsPassed(items []CompletionItemStatus) bool {
	for _, item := range items {
		if !item.Pass {
			return false
		}
	}
	return true
}

// evaluateImplicitContract 在运行没有声明完成契约时，用图结构合成证据
// （S4）：所有节点已有结论，agent 节点完成且不是未验证的兜底。
//
// 未验证 / 结果没落定 / 被中止都算硬缺口。此前它们只标 needs_user 等用户确认，
// 而确认动作没有生产入口，任务只能反复 park；现在它们照常驳回，Router 拿到
// completion_blocked 后用 router_read_node_session + router_reconcile_node 定论。
func evaluateImplicitContract(run *Runflow, rows []RunflowNode, rowsErr error) []CompletionItemStatus {
	terminal := CompletionItemStatus{ID: "nodes_terminal", Label: "所有节点都已结束", Kind: "_implicit_terminal"}
	if rowsErr != nil {
		terminal.Detail = "读取节点运行失败：" + rowsErr.Error()
		return []CompletionItemStatus{terminal}
	}
	items := make([]CompletionItemStatus, 0, len(run.Graph.Nodes)+1)
	var open []string
	for _, node := range run.Graph.Nodes {
		if completionNodeHasConclusion(run, rows, node.ID) {
			continue
		}
		open = append(open, node.ID)
	}
	if len(open) > 0 {
		terminal.Detail = "这些节点还没有结论：" + strings.Join(open, "、")
	} else {
		terminal.Pass = true
		terminal.Detail = "全部节点都已收尾"
	}
	items = append(items, terminal)

	for _, node := range run.Graph.Nodes {
		if node.Kind != "" && node.Kind != NodeKindAgent {
			continue
		}
		item := CompletionItemStatus{ID: "node:" + node.ID, Kind: CompletionKindNodeDone, NodeID: node.ID}
		if strings.TrimSpace(node.Name) != "" {
			item.Label = node.Name
		} else {
			item.Label = node.ID
		}
		latest, ok := completionNodeEvidenceRun(rows, node.ID)
		if !ok {
			item.Detail = "节点没有执行记录"
			items = append(items, item)
			continue
		}
		switch latest.Status {
		case RunflowNodeSuccess, RunflowNodeSkipped:
			if unverified, _ := latest.Output["unverified"].(bool); unverified {
				item.Detail = fmt.Sprintf("节点 %s 自称完成，但结论没被核对过（转换器兜底）；"+
					"读它的会话判清活干没干完，再用 router_reconcile_node 定论", node.ID)
			} else {
				item.Pass = true
				item.Detail = "节点已完成"
			}
		case RunflowNodeUnknown:
			item.Detail = fmt.Sprintf("节点 %s 结果没有落定（多为服务重启时无法确认副作用）；"+
				"读它的会话判清，再用 router_reconcile_node 定论", node.ID)
		case RunflowNodeCancelled:
			item.Detail = fmt.Sprintf("节点 %s 在这一轮被中止；活没干完就 router_resume_node，"+
				"已被后续轮次做完就 router_reconcile_node 定论", node.ID)
		case RunflowNodeFail:
			item.Detail = "节点执行失败"
		default:
			item.Detail = fmt.Sprintf("节点状态是 %s，还没有完成结论", latest.Status)
		}
		items = append(items, item)
	}
	return items
}

func evaluateFileExists(ctx context.Context, item *CompletionItemStatus, s *Service, store *TaskStore, task Task, req CompletionRequirement, rows []RunflowNode, rowsErr error) {
	roots, err := completionWorkspaceRoots(ctx, s, store, task, rows, rowsErr, req.NodeID)
	if err != nil {
		item.Detail = err.Error()
		return
	}
	full, source, err := completionResolveEvidence(roots, req.Path, req.NodeID)
	if err != nil {
		item.Detail = err.Error()
		return
	}
	if err := completionGuardSymlinkEscape(roots, full, req.Path); err != nil {
		item.Detail = err.Error()
		return
	}
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		item.Detail = fmt.Sprintf("文件不存在：%s（在 %s）。已试过的根：%s", strings.TrimSpace(req.Path), source, completionRootSummary(roots))
		return
	}
	if err != nil {
		item.Detail = fmt.Sprintf("无法检查 %s：%v", strings.TrimSpace(req.Path), err)
		return
	}
	if info.Mode()&os.ModeSymlink != 0 {
		item.Detail = fmt.Sprintf("%s 是符号链接，不跟随链接判断是否存在", strings.TrimSpace(req.Path))
		return
	}
	item.Pass = true
	item.Detail = fmt.Sprintf("存在：%s（在 %s）", strings.TrimSpace(req.Path), source)
}

// completionNodeEvidenceRun 取某个节点的证据行：优先顶层最新 attempt，该节点只有
// Loop 行时退回最新的 Loop 行。
//
// 为什么要退回 Loop 行：Loop 内部节点的行带 LoopPath，此前一律跳过，于是循环节点的
// node_done 永远报「还没有任何一次尝试」—— 而它其实跑过。补做事件
// （supervisionEvidenceFailedNodes）此前不过滤，同一节点又被算成「跑得失败、可重试」：
// 同一个节点既「没跑过」又「跑失败了」，两句同时给用户看。现在证据侧读得到真相，
// 重试侧仍然只认顶层行（router_resume_node 只接受顶层行，见 latestTopLevelRow）。
func completionNodeEvidenceRun(rows []RunflowNode, nodeID string) (RunflowNode, bool) {
	pick := func(topLevelOnly bool) (RunflowNode, bool) {
		var latest RunflowNode
		found := false
		for _, row := range rows {
			if row.NodeID != nodeID {
				continue
			}
			if (strings.TrimSpace(row.LoopPath) == "") != topLevelOnly {
				continue
			}
			if !found || row.Attempt > latest.Attempt {
				latest, found = row, true
			}
		}
		return latest, found
	}
	if latest, ok := pick(true); ok {
		return latest, true
	}
	return pick(false)
}

func completionOutputHasValue(output map[string]any, key string) bool {
	value, ok := output[key]
	if !ok || value == nil {
		return false
	}
	if text, isText := value.(string); isText {
		return strings.TrimSpace(text) != ""
	}
	return true
}
