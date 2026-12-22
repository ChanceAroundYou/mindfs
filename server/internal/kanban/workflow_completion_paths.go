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

// 完成契约里「证据落在哪个工作区」的解析：根集合的组装、相对/绝对路径的落点、
// 符号链接越界把关。拆出来是因为 workflow_completion_rules.go 已经顶到 500 行硬线。
func completionWorkspaceRoot(ctx context.Context, s *Service, store *TaskStore, task Task, rows []RunflowNode, rowsErr error, nodeID string) (string, string, error) {
	if nodeID = strings.TrimSpace(nodeID); nodeID != "" && rowsErr == nil {
		if latest, ok := completionNodeEvidenceRun(rows, nodeID); ok {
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
func completionWorkspaceRoots(ctx context.Context, s *Service, store *TaskStore, task Task, rows []RunflowNode, rowsErr error, nodeID string) (completionRoots, error) {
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

// completionResolvePath 把契约里的路径限制在工作区内。
//
// 相对路径按 allowed 里的根**逐个试**，取第一个真的存在的候选；都不存在才回落到
// primary 报错。为什么必须多根：任务跑在 .worktree/task-N 里，而库里 node_id 与
// worktree_path 大面积为空（本机 live 库：214 条验收项里 188 条无 node_id，373 行
// node run 的 worktree_path 全空），primary 于是落到项目根 —— 产物明明在
// .worktree/task-N 里、也明明在 allowed 里，旧实现却只拼 primary，于是报
// 「产物不存在（在 项目根）」。那是结构性假阴性，是用户说的「莫名其妙拦住」的主因。
//
// allowed 的顺序就是优先级：primary 先试，再项目根，再项目 git worktree。primary
// 命中时行为与改造前完全一致。
//
// 绝对路径只认已解析出的根集合（completionWorkspaceRoots）；nodeID 为空时不放行
// 绝对路径，避免无节点归属的证据绕过根解析。第二个返回值是命中的根标签，供详情
// 文案说明证据落在哪个工作区。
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
	// 回落用 primary：报错文案要指向最贴切的那个根，而不是「碰巧最后一个存在的」。
	fallback, fallbackLabel := filepath.Join(primary, clean), roots.source
	if fallback != primary && !strings.HasPrefix(fallback, primary+sep) {
		return "", "", fmt.Errorf("路径越出工作区：%s", rel)
	}
	for _, root := range roots.allowed {
		rootPath := filepath.Clean(root.path)
		full := filepath.Join(rootPath, clean)
		if full != rootPath && !strings.HasPrefix(full, rootPath+sep) {
			continue // 拼出来越界的根跳过，不拿它当证据
		}
		if _, err := os.Lstat(full); err == nil {
			return full, root.label, nil
		}
	}
	return fallback, fallbackLabel, nil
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

// completionSuffixProbeLimit 是每个根里后缀探测的候选上限。只需要判断「是不是唯一」，
// 拿到 2 条就够否掉唯一性，所以取一个很小的数。
const completionSuffixProbeLimit = 2

// completionResolveEvidence 是完成证据实际用的解析入口：先按「根 + 相对路径」逐根
// 试（completionResolvePath），拼不出存在的文件时再按**路径后缀**在所有允许根里
// 找唯一候选。
//
// 为什么需要后缀这一档：登记证据的一方（节点、Router）写的是它眼里的工作路径，
// 而 completionResolvePath 要求的是「从根起算的完整路径」。本机 live 库里
// task_9d109a1a27bb29e7 登记的 `preferences/store.go`、`shared/agentTypes.ts`
// 实际在 `server/internal/preferences/store.go`、`web/src/shared/agentTypes.ts`
// —— 文件确实存在，四个已解析根都拼不出来，于是判「产物不存在」。那是结构性
// 假阴性，不是证据缺失。
//
// 只在**唯一命中**时采纳：后缀能同时匹配到两个根里的文件时不猜，交回原样让调用方
// 报「不存在」并附上试过的根，让登记方改成完整路径重登记。唯一命中时把解析出的
// 真实路径写进详情，事后可核对。
func completionResolveEvidence(roots completionRoots, rel, nodeID string) (string, string, error) {
	full, label, err := completionResolvePath(roots, rel, nodeID)
	if err != nil {
		return "", "", err
	}
	if _, statErr := os.Lstat(full); statErr == nil {
		return full, label, nil
	}
	candidates, ok := completionUniqueSuffixMatch(roots, rel)
	if !ok {
		return full, label, nil
	}
	// 根标签上标出这一条是后缀命中的：详情里的「在 <source>」要让事后核对的人
	// 看得出路径不是照登记原文拼出来的。
	return candidates.path, candidates.label + "·后缀唯一命中", nil
}

type completionSuffixMatch struct {
	path  string
	label string
}

// completionUniqueSuffixMatch 用 git 的 pathspec 在每个允许根里找「以 rel 结尾」的
// 已跟踪文件。只有一个候选时返回它；两个及以上、或一个都没有时返回 false。
//
// 非 git 项目、git 不可用都静默返回 false —— 后缀解析只是补假阴性的补丁，不能
// 把「查不了」变成错误。
func completionUniqueSuffixMatch(roots completionRoots, rel string) (completionSuffixMatch, bool) {
	clean := filepath.Clean(strings.TrimSpace(rel))
	if clean == "" || clean == "." || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return completionSuffixMatch{}, false
	}
	spec := "*" + filepath.ToSlash(clean)
	seen := map[string]bool{}
	var found []completionSuffixMatch
	for _, root := range roots.allowed {
		rootPath := filepath.Clean(root.path)
		items, err := gitview.ListTrackedMatching(context.Background(), rootPath, spec, completionSuffixProbeLimit)
		if err != nil {
			continue
		}
		for _, item := range items {
			item = strings.TrimSpace(item)
			if item == "" || seen[item+"\x00"+rootPath] {
				continue
			}
			seen[item+"\x00"+rootPath] = true
			found = append(found, completionSuffixMatch{
				path:  filepath.Join(rootPath, filepath.FromSlash(item)),
				label: root.label,
			})
		}
	}
	if len(found) != 1 {
		return completionSuffixMatch{}, false
	}
	return found[0], true
}

// completionRootSummary 把试过的根写成一句可读的话，供「产物不存在」的详情附上。
// 登记方看到它才知道自己该把路径写成什么样。
func completionRootSummary(roots completionRoots) string {
	parts := make([]string, 0, len(roots.allowed))
	for _, root := range roots.allowed {
		parts = append(parts, root.label+"="+root.path)
	}
	return strings.Join(parts, "，")
}
