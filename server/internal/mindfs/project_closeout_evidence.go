package mindfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// projectCloseoutTier 由服务端事实推导收尾等级，调用方不能自报或降级：
// 交付全部是文档类产物、没有非文件成果、卡片原文存在且可解析、原文没有明确
// 要求独立复核时，属常规交付候选；其余一律严格，须独立复核 passed。
// 原文缺失、解析失败或无交付声明都保守归严格——声明只是候选条件，真实变更
// 范围由 projectRoutineDeliveryDocsOnly 另行核对。
func projectCloseoutTier(ctx context.Context, store *TaskStore, task Task, items []AcceptanceItemInput) (bool, error) {
	if len(items) == 0 || projectExplicitReviewDemand(task.Name) || projectExplicitReviewDemand(latestUserMessageBody(ctx, store, task.ID)) {
		return false, nil
	}
	edit, err := projectTaskEditStateForTask(ctx, store, task)
	if err != nil {
		return false, err
	}
	if projectExplicitReviewDemand(edit.Goal) || slices.ContainsFunc(edit.Acceptance, projectExplicitReviewDemand) {
		return false, nil
	}
	for _, item := range items {
		if item.EvidenceClass != AcceptanceArtifact || !projectRoutineDocRef(item.EvidenceRef) {
			return false, nil
		}
	}
	events, err := store.ListEvents(ctx, task.ID)
	if err != nil {
		return false, err
	}
	origin := false
	for _, event := range events {
		if event.Type != "task_created" {
			continue
		}
		origin = true
		var payload struct {
			Input string `json:"input"`
		}
		if json.Unmarshal([]byte(event.Payload), &payload) != nil {
			return false, nil
		}
		if strings.TrimSpace(payload.Input) == "" || projectExplicitReviewDemand(payload.Input) {
			return false, nil
		}
	}
	return origin, nil
}

// projectRoutineCloseoutAllowed 判定未通过的复核能否走负责人核实路径，返回绑定的
// 交付提交。复核在途（running）或结果未知时一律等待原事件，避免重复审批；
// failed 不自动判缺陷也不自动通过：复核列出的具体缺口是实质问题，不能直接
// 完成，只有记录了原因的工具限制/未完成才交负责人凭可追溯补证核实。等级由
// 声明与真实变更范围共同判定，工作区必须已提交且干净。
func projectRoutineCloseoutAllowed(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, review ProjectDeliveryReview, proposed []AcceptanceItemInput, saved []AcceptanceItem) (string, bool, error) {
	if review.Status != "not_requested" && review.Status != "failed" {
		return "", false, nil
	}
	if run == nil || (review.Status == "failed" && !projectRoutineFailedReviewAllows(review)) {
		return "", false, nil
	}
	if ok, err := projectCloseoutTier(ctx, store, task, projectCloseoutTierItems(run, saved, proposed)); err != nil || !ok {
		return "", false, err
	}
	path, err := projectCloseoutWorkspace(ctx, svc, task)
	if err != nil {
		return "", false, err
	}
	clean, err := captureProjectGitIdentity(ctx, path, true)
	if err != nil {
		return "", false, err
	}
	if !clean.Git {
		return "", false, nil
	}
	if clean.Dirty {
		return "", false, errors.New("project closeout: delivery not committed; owner-verified closeout requires a clean committed workspace")
	}
	if review.Status == "failed" {
		// A later tool error cannot erase a substantive rejection or an
		// unresolved receipt for the same Run.
		rows, err := store.db.QueryContext(ctx, "SELECT "+projectReviewCols+" FROM project_delivery_reviews WHERE task_id=? AND run_id=? AND action_id!=?", task.ID, run.ID, review.ActionID)
		if err != nil {
			return "", false, err
		}
		defer rows.Close()
		for rows.Next() {
			previous, err := scanProjectReview(rows)
			if err != nil {
				return "", false, err
			}
			if previous.Status != "failed" || !projectRoutineFailedReviewAllows(previous) {
				return "", false, nil
			}
		}
		if err := rows.Err(); err != nil {
			return "", false, err
		}
		if review.RunRevision != run.Revision || review.GraphHash != "" && review.GraphHash != run.GraphHash || review.Baseline.NonfileDigest != "" {
			return "", false, nil
		}
		if review.Baseline.Git {
			if err := VerifyProjectDeliveryBaseline(ctx, path, review.Baseline); err != nil {
				return "", false, err
			}
		}
		if err := verifyProjectReviewInputs(ctx, store, task, run, review.Baseline); err != nil {
			return "", false, err
		}
	}
	ok, err := projectRoutineDeliveryDocsOnly(ctx, path, run.IntegrationBranch, clean.Commit)
	if err != nil || !ok {
		return "", false, err
	}
	return clean.Commit, true, nil
}

// projectRoutineFailedReviewAllows 区分实质失败与工具限制：复核者列出的具体
// findings/missing 是实质问题，必须返修而不是负责人核实放行；失败但无 findings
// 时，只有记录了原因（未完成、工具受限、输出不可解析等）才算工具限制，可凭
// 绑定当前提交的补证核实；失败原因无记录时不得默认可降级。
func projectRoutineFailedReviewAllows(review ProjectDeliveryReview) bool {
	if len(review.Findings) > 0 {
		return false
	}
	// A negative verdict may have empty findings. Only known execution
	// failures qualify, never an arbitrary error, missing scope or stale read.
	switch strings.TrimSpace(review.Error) {
	case "review lacks file evidence", "review did not complete", "context deadline exceeded",
		"project review: expected one JSON object", "project review: findings must be a string array",
		"project review: missing must be a string array":
		return true
	}
	return false
}

// projectCloseoutWorkspace 解析收尾门实际使用的交付工作区：任务工作树优先，
// 老式代码任务可落在项目根。
func projectCloseoutWorkspace(ctx context.Context, svc *Service, task Task) (string, error) {
	if path := strings.TrimSpace(task.WorktreePath); path != "" {
		return path, nil
	}
	if task.CreateWorktree {
		return "", errors.New("project closeout: task worktree missing")
	}
	if svc == nil || svc.Roots == nil {
		return "", errors.New("project closeout: no root provider")
	}
	rootInfo, err := svc.Roots.GetRoot(task.RootID)
	if err != nil {
		return "", err
	}
	return rootInfo.RootPath, nil
}

// Use the Run's integration target. When it names the task branch itself,
// only a unique local main/master can supply the missing fork point. A
// sibling task branch can contain part of this delivery and hide code.
func projectDeliveryFork(ctx context.Context, path, integration, commit string) (string, error) {
	return projectDeliveryForkForRead(ctx, path, integration, commit, false)
}

var errNoDistinctDelivery = errors.New("project delivery: task tip already on mainline without a provable merge range")

func projectDeliveryForkForRead(ctx context.Context, path, integration, commit string, inspectMerged bool) (string, error) {
	return projectDeliveryForkForReadMode(ctx, path, integration, commit, inspectMerged, false)
}

func projectDeliveryForkForReadMode(ctx context.Context, path, integration, commit string, inspectMerged, directRoot bool) (string, error) {
	branch, err := projectBaselineGit(ctx, path, "symbolic-ref", "--short", "HEAD")
	if err != nil || len(branch) == 0 {
		return "", nil
	}
	target := strings.TrimPrefix(strings.TrimSpace(integration), "refs/heads/")
	if target == "" || target == string(branch) {
		refs, err := projectBaselineGit(ctx, path, "for-each-ref", "--format=%(refname)", "refs/heads/main", "refs/heads/master")
		if err != nil || (string(refs) != "refs/heads/main" && string(refs) != "refs/heads/master") {
			return "", nil
		}
		target = strings.TrimPrefix(string(refs), "refs/heads/")
	}
	if target == string(branch) {
		if directRoot && (target == "main" || target == "master") {
			return "", errNoDistinctDelivery
		}
		return "", nil
	}
	out, err := projectBaselineGit(ctx, path, "merge-base", "--all", "refs/heads/"+target, commit)
	bases := strings.Fields(string(out))
	if err == nil && len(bases) == 1 && bases[0] == commit && inspectMerged {
		// Recover only the unique reachable merge of this exact task tip.
		// Do not use HEAD^ or the current main tree as the original baseline.
		parents, err := ownerGitOutput(ctx, path, "log", "--merges",
			"--format=%P", "--ancestry-path", commit+"..refs/heads/"+target, "--")
		if err != nil {
			return "", err
		}
		var first string
		for _, line := range strings.Split(string(parents), "\n") {
			p := strings.Fields(line)
			if len(p) == 2 && p[1] == commit {
				if first != "" {
					return "", nil
				}
				first = p[0]
			}
		}
		if first == "" {
			return "", errNoDistinctDelivery
		}
		out, err = projectBaselineGit(ctx, path, "merge-base", "--all", first, commit)
		bases = strings.Fields(string(out))
	}
	if err != nil || len(bases) != 1 || bases[0] == commit {
		return "", nil
	}
	return bases[0], nil
}

func ownerNoDistinctDeliveryGuidance(directRoot, nodeTrees bool) (string, string) {
	reason := "任务提交已在集成历史中，无法独立还原交付范围。"
	if directRoot {
		reason = "项目根的当前分支就是集成分支，无法独立还原任务交付范围。"
		if !nodeTrees {
			return "用 router_git_inspect 查项目根原提交，省略 task_id 和 worktree_id。核对节点结果和已有独审。已通过且无既往负责人裁决时，按验收条件判断能否直接 project_complete_task。需新独审且范围明确时列齐 delivery_files 和依赖。无 snapshot 不得构造 owner_decision。", reason
		}
	}
	return "逐项核对 node_worktrees 的当前 Run 节点与工作树登记、分支 HEAD 及合并或冲突记录。不能用登记线索代替交付快照。先核查原提交或文件证据。", reason
}

func projectRoutineDeliveryDocsOnly(ctx context.Context, path, integration, commit string) (bool, error) {
	base, err := projectDeliveryFork(ctx, path, integration, commit)
	if err != nil || base == "" {
		return false, err
	}
	// Include deletions, type changes and both sides of renames. Raw mode
	// also distinguishes text files from executables, links and submodules.
	changed, err := projectBaselineGit(ctx, path, "diff", "--raw", "-z", "--no-renames", base, commit)
	if err != nil || len(changed) == 0 {
		return false, nil
	}
	fields := strings.Split(string(changed), "\x00")
	if len(fields)%2 != 1 || fields[len(fields)-1] != "" {
		return false, nil
	}
	for i := 0; i+1 < len(fields); i += 2 {
		modes := strings.Fields(fields[i])
		if len(modes) != 5 || (modes[0] != ":100644" && modes[0] != ":000000") || (modes[1] != "100644" && modes[1] != "000000") || !projectRoutineDocRef(fields[i+1]) || ownerCodeDisguisedAsDocument(fields[i+1]) {
			return false, nil
		}
		if modes[1] == "100644" {
			// Inspect the same Git object as the delivery, even if the
			// checkout has changed or skip-worktree hides local edits.
			doc, err := ownerGitOutput(ctx, path, "cat-file", "blob", commit+":"+fields[i+1])
			if err != nil || ownerDocumentLooksLikeCode(doc) || !utf8.Valid(doc) || bytes.IndexByte(doc, 0) >= 0 {
				return false, nil
			}
		}
	}
	return true, nil
}

// verifyProjectRoutineArtifactsCommitted 要求常规路径的每个产物来自正确工作树、
// 在绑定提交中受控且内容与提交一致：被忽略或未入库的文件不能充当交付。
func verifyProjectRoutineArtifactsCommitted(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, items []AcceptanceItemInput, baseline ProjectDeliveryBaseline) error {
	var rows []RunflowNode
	if run != nil {
		var err error
		rows, err = store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for i, item := range items {
		if item.EvidenceClass != AcceptanceArtifact {
			continue
		}
		roots, err := completionWorkspaceRoots(ctx, svc, store, task, rows, nil, item.NodeID)
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: %w", i+1, err)
		}
		candidates := []completionRoot{{path: roots.primary}}
		if item.NodeID == "" {
			for _, v := range roots.allowed {
				if v.label == "项目根" {
					candidates = append(candidates, v)
				}
			}
		}
		full, _, err := completionResolveEvidence(roots, item.EvidenceRef, item.NodeID)
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: %w", i+1, err)
		}
		root, rel := "", ""
		for _, candidate := range candidates {
			r, e := filepath.Rel(candidate.path, full)
			if e == nil && filepath.IsLocal(r) && r != ".." {
				root, rel = candidate.path, r
				break
			}
		}
		if root == "" {
			return fmt.Errorf("project closeout: acceptance item %d: artifact outside workspace: %s", i+1, item.EvidenceRef)
		}
		key := root + "\x00" + rel
		if seen[key] {
			continue
		}
		seen[key] = true
		relative, err := filepath.Rel(baseline.Root, full)
		if err != nil || !filepath.IsLocal(relative) {
			return fmt.Errorf("project closeout: acceptance item %d: artifact outside delivery tree", i+1)
		}
		// Resolve an exact tree entry, not a Git pathspec. Compare the bytes
		// even when status was suppressed by assume-unchanged or skip-worktree.
		blobOID, err := projectFixedCommitRegularBlob(ctx, baseline.Root, baseline.Commit, relative)
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: artifact %q is not committed in the workspace", i+1, item.EvidenceRef)
		}
		hash, err := projectBaselineGit(ctx, baseline.Root, "hash-object", "--no-filters", "--", relative)
		if err != nil || string(hash) != blobOID {
			return fmt.Errorf("project closeout: acceptance item %d: artifact %q differs from its commit", i+1, item.EvidenceRef)
		}
	}
	return nil
}

// A source filename with a document suffix is not an ordinary document.
func ownerCodeDisguisedAsDocument(name string) bool {
	base := strings.TrimSuffix(strings.ToLower(name), strings.ToLower(filepath.Ext(name)))
	return slices.Contains([]string{".go", ".ts", ".tsx", ".js", ".jsx", ".css", ".py", ".rs", ".java", ".kt", ".swift", ".sh", ".bash", ".sql"}, filepath.Ext(base))
}

// Source files sometimes use a document extension. Recognize common source
// headers even when no interpreter line or source suffix is present.
func ownerDocumentLooksLikeCode(doc []byte) bool {
	text := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(doc), "\ufeff")))
	for _, prefix := range []string{"#!", "package ", "import ", "def ", "class ", "function ", "const ", "let ", "var ", "<?php", "<script"} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

var projectRoutineDocExts = []string{".md", ".markdown", ".txt", ".rst", ".adoc"}

func projectRoutineDocRef(ref string) bool {
	return slices.ContainsFunc(projectRoutineDocExts, func(ext string) bool {
		return strings.HasSuffix(strings.ToLower(ref), ext)
	})
}

// Explicit reviewer requirements and high-risk actions take precedence
// over the file extension. Keep ambiguous requests on the strict path.
func projectExplicitReviewDemand(input string) bool {
	// Match a marker even when the request uses a hyphen, punctuation
	// or a line break between words (peer-review, security / audit).
	text := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, input)
	// A waiver of ordinary review never waives a separate risk marker.
	for _, waiver := range []string{"无需独立复核", "无需复核", "无需独审", "无需独立审查", "独立完成", "独立开发", "独立工作树"} {
		text = strings.ReplaceAll(text, waiver, "")
	}
	for _, term := range []string{
		"独审", "独立", "复核", "复审", "评审", "审查", "审计", "交叉验证", "另一个模型", "第三方审", "第三方批准",
		"安全", "高风险", "部署", "上线", "发版", "权限", "密钥", "停服", "数据迁移", "删除数据",
		"security", "audit", "independent", "secondreview", "peerreview", "manualreview", "reviewrequired",
		"requirereview", "requiresreview", "reviewisrequired", "pleasereview", "mustreview", "mustbereviewed", "reviewbefore", "thirdpartyreview", "thirdpartyapproval",
		"highrisk", "deploy", "production", "permission", "credentials",
	} {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// validateProjectAcceptanceEvidence checks proposed evidence without writing it.
// File evidence must be a regular file bound to the correct worktree;
// path resolution and symlink checks are shared with completion evaluation.
func validateProjectAcceptanceEvidence(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, items []AcceptanceItemInput) error {
	if store == nil {
		return fmt.Errorf("project closeout: task store required")
	}
	var rows []RunflowNode
	if run != nil {
		var err error
		rows, err = store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return fmt.Errorf("project closeout: read nodes: %w", err)
		}
	}
	nonfile := false
	for i, item := range items {
		if item.EvidenceClass == AcceptanceIndependentVerification {
			nonfile = true
			if !projectNonfileReviewed(ctx, svc, store, task, run, item.NodeID, item.EvidenceRef) {
				return fmt.Errorf("project closeout: acceptance item %d: non-file evidence unavailable", i+1)
			}
			continue
		}
		if item.EvidenceClass != AcceptanceArtifact {
			return fmt.Errorf("project closeout: acceptance item %d requires artifact evidence", i+1)
		}
		if item.NodeID != "" {
			node, ok := completionNodeEvidenceRun(rows, item.NodeID)
			if !ok {
				return fmt.Errorf("project closeout: acceptance item %d: unknown node %q", i+1, item.NodeID)
			}
			if path := strings.TrimSpace(node.WorktreePath); path != "" {
				info, err := os.Lstat(path)
				if err != nil || !info.IsDir() {
					return fmt.Errorf("project closeout: acceptance item %d: node worktree unavailable: %s", i+1, path)
				}
			}
		}
		if path := strings.TrimSpace(task.WorktreePath); path != "" && (task.WorktreeMissing || !projectEvidenceDirectory(path)) {
			return fmt.Errorf("project closeout: acceptance item %d: task worktree unavailable: %s", i+1, path)
		}
		roots, err := completionWorkspaceRoots(ctx, svc, store, task, rows, nil, item.NodeID)
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: %w", i+1, err)
		}
		// Never let an unrelated sibling worktree satisfy a node's evidence. When
		// no node worktree is declared, retain the selected task or project root.
		allowed := []completionRoot{{path: roots.primary, label: roots.source}}
		if item.NodeID == "" {
			for _, root := range roots.allowed {
				if root.label == "项目根" {
					allowed = append(allowed, root)
				}
			}
		}
		roots.allowed = allowed
		full, _, err := completionResolveEvidence(roots, item.EvidenceRef, item.NodeID)
		if err == nil {
			err = completionGuardSymlinkEscape(roots, full, item.EvidenceRef)
		}
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: %w", i+1, err)
		}
		info, err := os.Lstat(full)
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: cannot inspect artifact %q: %w", i+1, item.EvidenceRef, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("project closeout: acceptance item %d: artifact %q is not a regular file", i+1, item.EvidenceRef)
		}
	}
	if nonfile {
		for _, item := range items {
			if item.EvidenceClass != AcceptanceIndependentVerification {
				return fmt.Errorf("project closeout: non-file scope excludes file delivery")
			}
		}
	}
	return nil
}

func projectEvidenceDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}
