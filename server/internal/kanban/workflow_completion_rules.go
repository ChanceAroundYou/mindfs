package kanban

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"mindfs/server/internal/gitview"
)

// 完成契约的逐条求值规则。每条规则只回答一个可以重算的问题，并且只取每个
// 节点**最新一次 attempt** —— 历史 attempt 是证据，不是现状；用「曾经成功过」
// 判定收尾会让重试失败的节点蒙混过关。
func evaluateCompletionRequirement(ctx context.Context, s *Service, store *TaskStore, task Task, run *WorkflowRun, rows []NodeRun, rowsErr error, req CompletionRequirement) CompletionItemStatus {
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

func evaluateNodeDone(item *CompletionItemStatus, rows []NodeRun, rowsErr error, req CompletionRequirement) {
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" {
		item.Detail = "证据没有指定节点"
		return
	}
	if rowsErr != nil {
		item.Detail = "读取节点运行失败：" + rowsErr.Error()
		return
	}
	latest, ok := latestTopLevelNodeRun(rows, nodeID)
	if !ok {
		item.Detail = fmt.Sprintf("节点 %s 还没有任何一次尝试", nodeID)
		return
	}
	if latest.Status != NodeRunSuccess {
		item.Detail = fmt.Sprintf("节点 %s 最新一次尝试是 %s，不是成功", nodeID, latest.Status)
		return
	}
	outcome, _ := latest.Output["outcome"].(string)
	if strings.TrimSpace(outcome) != "done" {
		item.Detail = fmt.Sprintf("节点 %s 的结论不是 done（%s）", nodeID, strings.TrimSpace(outcome))
		return
	}
	// 结果转换器读不懂模型输出时会兜底出一个 done。那是「没能核对」，不是证据。
	// 证据资格没了，但节点本身是成功的：这条缺口只能由人确认，不判失败。
	if unverified, _ := latest.Output["unverified"].(bool); unverified {
		item.NeedsUser = true
		item.Detail = fmt.Sprintf("节点 %s 的结论是转换器兜底的 done（没有核对过实际产出），需要你确认", nodeID)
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

func evaluateGateApproved(item *CompletionItemStatus, rows []NodeRun, rowsErr error, req CompletionRequirement) {
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" {
		item.Detail = "证据没有指定审批节点"
		return
	}
	if rowsErr != nil {
		item.Detail = "读取节点运行失败：" + rowsErr.Error()
		return
	}
	latest, ok := latestTopLevelNodeRun(rows, nodeID)
	if !ok {
		item.Detail = fmt.Sprintf("审批节点 %s 还没有任何一次尝试", nodeID)
		return
	}
	if latest.Status != NodeRunSuccess {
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

func evaluateAllNodesTerminal(item *CompletionItemStatus, run *WorkflowRun, rows []NodeRun, rowsErr error) {
	if rowsErr != nil {
		item.Detail = "读取节点运行失败：" + rowsErr.Error()
		return
	}
	if run == nil {
		item.Detail = "没有工作流运行"
		return
	}
	if workflowRunHasOpenNodes(run, rows) {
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
func completionNodeSettled(run *WorkflowRun, rows []NodeRun, nodeID string) bool {
	switch run.NodeStates[nodeID] {
	case NodeRunSuccess, NodeRunSkipped:
		return true
	}
	latest, ok := latestTopLevelNodeRun(rows, nodeID)
	if !ok {
		return false
	}
	return latest.Status == NodeRunSuccess || latest.Status == NodeRunSkipped
}

// completionNodeHasConclusion 是「这一轮对节点已有说法」：成功、跳过、失败、
// 结果未落定、被中止都算；只有 running/pending/queued/waiting_user 才叫没收尾。
func completionNodeHasConclusion(run *WorkflowRun, rows []NodeRun, nodeID string) bool {
	if completionNodeSettled(run, rows, nodeID) {
		return true
	}
	latest, ok := latestTopLevelNodeRun(rows, nodeID)
	if !ok {
		return false
	}
	switch latest.Status {
	case NodeRunFail, NodeRunUnknown, NodeRunCancelled:
		return true
	}
	return false
}

// completionItemSummary 把条目汇总成「是否完成」和「是否只差人确认」。
// NeedsUser 只在没有任何硬缺口时为真：混有真失败时仍按失败处理。
func completionItemSummary(items []CompletionItemStatus) (passed, needsUser bool) {
	passed = true
	onlyNeedsUser := false
	for _, item := range items {
		if item.Pass {
			continue
		}
		passed = false
		if !item.NeedsUser {
			return false, false
		}
		onlyNeedsUser = true
	}
	return passed, !passed && onlyNeedsUser
}

// evaluateImplicitContract 在运行没有声明完成契约时，用图结构合成证据
// （S4）：所有节点已有结论，agent 节点完成且不是未验证的兜底。
// 结果未落定/被中止只要求人确认；失败、未收尾才是硬缺口。
func evaluateImplicitContract(run *WorkflowRun, rows []NodeRun, rowsErr error) []CompletionItemStatus {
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
		latest, ok := latestTopLevelNodeRun(rows, node.ID)
		if !ok {
			item.Detail = "节点没有执行记录"
			items = append(items, item)
			continue
		}
		switch latest.Status {
		case NodeRunSuccess, NodeRunSkipped:
			if unverified, _ := latest.Output["unverified"].(bool); unverified {
				item.NeedsUser = true
				item.Detail = "节点自称完成但标记为未验证，需要你确认"
			} else {
				item.Pass = true
				item.Detail = "节点已完成"
			}
		case NodeRunUnknown:
			item.NeedsUser = true
			item.Detail = "节点结果没有落定（多为服务重启时无法确认副作用），需要你确认"
		case NodeRunCancelled:
			item.NeedsUser = true
			item.Detail = "节点在这一轮被中止，需要你确认是否已由后续轮次完成"
		case NodeRunFail:
			item.Detail = "节点执行失败"
		default:
			item.Detail = fmt.Sprintf("节点状态是 %s，还没有完成结论", latest.Status)
		}
		items = append(items, item)
	}
	return items
}

func evaluateFileExists(ctx context.Context, item *CompletionItemStatus, s *Service, store *TaskStore, task Task, req CompletionRequirement, rows []NodeRun, rowsErr error) {
	roots, err := completionWorkspaceRoots(ctx, s, store, task, rows, rowsErr, req.NodeID)
	if err != nil {
		item.Detail = err.Error()
		return
	}
	full, source, err := completionResolvePath(roots, req.Path, req.NodeID)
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
		item.Detail = fmt.Sprintf("文件不存在：%s（在 %s）", strings.TrimSpace(req.Path), source)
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

// completionWorkspaceRoot 按「节点最新 attempt 的独立工作树 → 任务工作树 →
// 项目根」解析相对路径的基准。前两级都为空时退回项目根，保证脚本类节点也能
// 核对项目内的产物。
func completionWorkspaceRoot(ctx context.Context, s *Service, store *TaskStore, task Task, rows []NodeRun, rowsErr error, nodeID string) (string, string, error) {
	if nodeID = strings.TrimSpace(nodeID); nodeID != "" && rowsErr == nil {
		if latest, ok := latestTopLevelNodeRun(rows, nodeID); ok {
			if path := strings.TrimSpace(latest.WorktreePath); path != "" {
				if info, err := os.Lstat(path); err == nil && info.IsDir() {
					return path, "节点工作树", nil
				}
			}
		}
	}
	if path := strings.TrimSpace(task.WorktreePath); path != "" && !task.WorktreeMissing {
		if info, err := os.Lstat(path); err == nil && info.IsDir() {
			return path, "任务工作树", nil
		}
	}
	if s == nil || s.Roots == nil {
		return "", "", errors.New("无法解析项目根：服务没有根目录提供者")
	}
	root, err := s.Roots.GetRoot(task.RootID)
	if err != nil {
		return "", "", fmt.Errorf("无法解析项目根：%v", err)
	}
	if strings.TrimSpace(root.RootPath) == "" {
		return "", "", errors.New("无法解析项目根：路径为空")
	}
	_ = ctx
	_ = store
	return root.RootPath, "项目根", nil
}

// completionRoot 是绝对路径包含性检查允许落在其内的一个根。
type completionRoot struct {
	path  string
	label string
}

// completionRoots 是一次求值里可用的根集合：primary 是相对路径的基准，
// allowed 是绝对路径允许的全部根（primary + 项目根 + 项目 git worktree）。
type completionRoots struct {
	primary string
	source  string
	allowed []completionRoot
}

func (r *completionRoots) add(path, label string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	clean := filepath.Clean(path)
	for _, existing := range r.allowed {
		if filepath.Clean(existing.path) == clean {
			return
		}
	}
	r.allowed = append(r.allowed, completionRoot{path: clean, label: label})
}

// match 返回包含 path 的根（根自身也算包含）。
func (r completionRoots) match(path string) (completionRoot, bool) {
	clean := filepath.Clean(path)
	sep := string(filepath.Separator)
	for _, root := range r.allowed {
		rootPath := filepath.Clean(root.path)
		if clean == rootPath || strings.HasPrefix(clean, rootPath+sep) {
			return root, true
		}
	}
	return completionRoot{}, false
}

// completionWorkspaceRoots 在三级根解析之上补第四个绝对路径来源：项目根执行
// `git worktree list` 列出的真实工作树。G-ZM 的决定（2026-12-15 用户确认）：
// 证据写在项目兄弟工作树的场景（#79：节点/任务都没有记录工作树，路径只出现在
// 节点 prompt 里）必须能被包含性检查接住，否则整个运行只能接受 blocked。相对
// 路径仍只以 primary 为基准；git 不可用或非 git 项目时静默跳过，行为与改造前
// 一致。
func completionWorkspaceRoots(ctx context.Context, s *Service, store *TaskStore, task Task, rows []NodeRun, rowsErr error, nodeID string) (completionRoots, error) {
	primary, source, err := completionWorkspaceRoot(ctx, s, store, task, rows, rowsErr, nodeID)
	if err != nil {
		return completionRoots{}, err
	}
	roots := completionRoots{primary: primary, source: source}
	roots.add(primary, source)
	projectRoot := ""
	if s != nil && s.Roots != nil {
		if root, err := s.Roots.GetRoot(task.RootID); err == nil {
			projectRoot = root.RootPath
		}
	}
	roots.add(projectRoot, "项目根")
	// 只在项目根真的是 git 仓库时列工作树：非 git 项目走 rev-parse 会每次收尾
	// 打一条 command.error 日志，属于把「没有」当成错误。`.git` 是文件还是目录
	// 都算（链接式 worktree 的主 checkout 是目录）。
	if strings.TrimSpace(projectRoot) != "" {
		if _, err := os.Stat(filepath.Join(projectRoot, ".git")); err == nil {
			if list, err := gitview.ListWorktrees(ctx, projectRoot); err == nil {
				for _, item := range list.Items {
					roots.add(item.Path, "项目工作树")
				}
			}
		}
	}
	return roots, nil
}

// completionResolvePath 把契约里的路径限制在工作区内。相对路径拼到 primary 上；
// 绝对路径只认已解析出的根集合（completionWorkspaceRoots：节点工作树→任务工作树
// →项目根→项目 git worktree）——节点带 NodeID 时契约常写工作树内绝对路径，#79
// 即卡在这里。nodeID 为空时不放行绝对路径，避免无节点归属的证据绕过根解析。
// 第二个返回值是命中的根标签，供详情文案说明证据落在哪个工作区。
// 只做字符串归一，最终是否真的在根内由这里的判断决定，绝不依赖调用方传参
// 的整洁程度；符号链接越界由 completionGuardSymlinkEscape 在上层共用同一把关。
func completionResolvePath(roots completionRoots, rel string, nodeID string) (string, string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", "", errors.New("证据没有指定路径")
	}
	primary := filepath.Clean(roots.primary)
	sep := string(filepath.Separator)
	if filepath.IsAbs(rel) {
		if strings.TrimSpace(nodeID) == "" {
			return "", "", fmt.Errorf("不接受绝对路径：%s", rel)
		}
		full := filepath.Clean(rel)
		matched, ok := roots.match(full)
		if !ok {
			return "", "", fmt.Errorf("绝对路径 %s 不在工作区根 %s 内", rel, primary)
		}
		return full, matched.label, nil
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+sep) {
		return "", "", fmt.Errorf("路径越出工作区：%s", rel)
	}
	full := filepath.Join(primary, clean)
	if full != primary && !strings.HasPrefix(full, primary+sep) {
		return "", "", fmt.Errorf("路径越出工作区：%s", rel)
	}
	return full, roots.source, nil
}

// completionGuardSymlinkEscape 逐段解析路径上的符号链接。父目录是链接时，
// Lstat 只看最后一段会把整条越界路径当成存在 —— 这里按真实路径重新判一次。
// 每个允许的根都先解析成真实路径，命中任一即放行；链接指向所有根之外仍拦截。
func completionGuardSymlinkEscape(roots completionRoots, full, rel string) error {
	parent, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // 目录都不存在，Lstat 会报「文件不存在」
		}
		return fmt.Errorf("无法解析 %s 的上级目录：%v", strings.TrimSpace(rel), err)
	}
	parent = filepath.Clean(parent)
	sep := string(filepath.Separator)
	realRoots := make([]string, 0, len(roots.allowed))
	for _, root := range roots.allowed {
		realRoot := filepath.Clean(root.path)
		if resolved, err := filepath.EvalSymlinks(root.path); err == nil {
			realRoot = filepath.Clean(resolved)
		}
		realRoots = append(realRoots, realRoot)
	}
	inRoots := false
	for _, realRoot := range realRoots {
		if parent == realRoot || strings.HasPrefix(parent, realRoot+sep) {
			inRoots = true
			break
		}
	}
	if !inRoots {
		return fmt.Errorf("%s 的上级目录链接到工作区之外，不作为证据", strings.TrimSpace(rel))
	}
	return nil
}

// latestTopLevelNodeRun 取某个顶层节点最新 attempt 的行。Loop 内部节点的行
// 带 LoopPath，不属于同名顶层节点的证据。
func latestTopLevelNodeRun(rows []NodeRun, nodeID string) (NodeRun, bool) {
	var latest NodeRun
	found := false
	for _, row := range rows {
		if row.NodeID != nodeID || strings.TrimSpace(row.LoopPath) != "" {
			continue
		}
		if !found || row.Attempt > latest.Attempt {
			latest = row
			found = true
		}
	}
	return latest, found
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
