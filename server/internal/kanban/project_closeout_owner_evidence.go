package kanban

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// A cursor belongs to this read tool's bound turn. A new version cannot
// supply the tail of a different diff or a receipt for skipped pages.
type ownerEvidencePages struct {
	mu   sync.Mutex
	page map[string]ownerEvidenceCursor
}

type ownerEvidenceCursor struct {
	snapshot string
	next     int
}

type ownerEvidence struct {
	baseline                             ProjectDeliveryBaseline
	fork, branch, body, digest, snapshot string
	files                                []string
	reports                              map[string]string
	omittedDocuments                     []string
	reviews                              []ProjectDeliveryReview
	policy                               []string
}

func (p *ownerEvidencePages) inspect(ctx context.Context, svc *Service, store *TaskStore, id, runID string, offset int, pageSize int) (string, error) {
	if pageSize == 0 {
		pageSize = 12000
	}
	if pageSize < 1 || pageSize > 48000 {
		return "", errors.New("INVALID_PAGE_SIZE")
	}
	task, err := readAcceptanceTask(ctx, store, id)
	if err != nil {
		return "", err
	}
	run, current, err := svc.runflowForTask(ctx, store, id)
	if err != nil || !current || run == nil || run.ID != runID || run.TaskID != id || isTerminalStatus(task.Status) || task.ArchivedAt != "" {
		return "", ErrProjectCutoverTargetMismatch
	}
	prior, err := lastOwnerReceipt(ctx, store, id, runID)
	if err != nil {
		return "", err
	}
	ev, err := readOwnerEvidence(ctx, svc, store, task, run, prior)
	if errors.Is(err, errNoDistinctDelivery) && offset == 0 {
		nodes, nodeErr := store.ListRunflowNodes(ctx, run.ID)
		if nodeErr != nil {
			return "", nodeErr
		}
		worktrees, nodeErr := ownerRunNodeWorktreeClues(ctx, store, task, run, nodes)
		if nodeErr != nil {
			return "", nodeErr
		}
		return marshalRouterToolJSON(map[string]any{
			"state": "no_distinct_delivery", "task_id": id, "run_id": runID, "revision": run.Revision,
			"commit": ev.baseline.Commit, "task_status": task.Status,
			"node_worktrees": worktrees,
			"next_step":      "逐项核对 node_worktrees 中的当前 Run 节点行与 worktree 登记、分支 HEAD 及合并/冲突记录；这些登记线索不构成任务交付快照。无法证明范围时，补充可独立核查的提交或文件证据后再登记验收。",
			"reason":         "任务提交已在集成历史中，无法独立还原交付范围。",
		})
	}
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if offset < 0 || offset >= len(ev.body) {
		return "", ErrProjectActionSubmitConflict
	}
	key := id + "\x00" + runID
	cursor, exists := p.page[key]
	if offset != 0 && (!exists || offset != cursor.next || cursor.snapshot != ev.snapshot) {
		return "", ErrProjectActionSubmitConflict
	}
	content, more := truncateRouterReadContent(ev.body[offset:], pageSize)
	if more && content == "" {
		return "", errors.New("INVALID_PAGE_SIZE: increase page_size to fit the next UTF-8 character")
	}
	out := map[string]any{"task_id": id, "run_id": runID, "revision": run.Revision, "commit": ev.baseline.Commit, "base": ev.fork, "offset": offset, "content": content, "policy_questions": ev.policy, "previous_action": prior.action}
	if more {
		if p.page == nil {
			p.page = make(map[string]ownerEvidenceCursor)
		}
		p.page[key] = ownerEvidenceCursor{snapshot: ev.snapshot, next: offset + len(content)}
		out["next_offset"] = offset + len(content)
	} else {
		delete(p.page, key)
		out["snapshot"] = ev.snapshot
	}
	if slices.Contains(ev.policy, "separate_node_workspace") {
		out["next_step"] = "核对 node_worktrees 中登记匹配的节点树与当前分支提交；未匹配或提交未验证的条目先修复登记/补齐可复查证据。节点树线索不能替代任务交付快照或直接验收。"
	}
	if len(ev.omittedDocuments) > 0 {
		out["document_notice"] = "omitted_documents 中的文档及其差异未纳入核读。请按指定提交逐份核查，不能据此认定已验证。"
	}
	return marshalRouterToolJSON(out)
}

func ownerReviewHistory(ctx context.Context, store *TaskStore, id, run string) ([]ProjectDeliveryReview, error) {
	var exists bool
	if err := store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name='project_delivery_reviews' AND type='table')").Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, "SELECT "+projectReviewCols+" FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid", id, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []ProjectDeliveryReview
	for rows.Next() {
		r, err := scanProjectReview(rows)
		if err != nil {
			return nil, err
		}
		history = append(history, r)
	}
	return history, rows.Err()
}

func readOwnerEvidence(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, prior ownerReceipt) (ownerEvidence, error) {
	var e ownerEvidence
	binding, target, err := ownerReadBinding(ctx, svc, store, task)
	if err != nil {
		return e, err
	}
	path, err := projectCloseoutWorkspace(ctx, svc, task)
	if err != nil {
		return e, err
	}
	if task.WorktreePath != "" {
		target, err = projectWorktreeTarget(ctx, store, target, task.ID, "")
		if err != nil {
			return e, err
		}
	}
	if filepath.Clean(path) != target.root {
		return e, ErrRouterReadCrossProject
	}
	e.baseline, err = CaptureProjectDeliveryBaseline(ctx, path)
	if err != nil || !e.baseline.Git || e.baseline.Dirty || filepath.Clean(path) != filepath.Clean(e.baseline.Root) {
		return e, errors.New("project delivery: owner inspection requires clean task Git root")
	}
	e.fork, err = projectDeliveryForkForRead(ctx, path, run.IntegrationBranch, e.baseline.Commit, task.WorktreePath != "")
	if errors.Is(err, errNoDistinctDelivery) {
		return e, err
	}
	if err != nil || e.fork == "" {
		return e, errors.New("project delivery: ambiguous delivery range")
	}
	branch, err := projectBaselineGit(ctx, path, "symbolic-ref", "HEAD")
	if err != nil {
		return e, err
	}
	e.branch = string(branch)
	patch, err := e.readPatch(ctx, target)
	if err != nil {
		return e, err
	}
	events, err := store.ListEvents(ctx, task.ID)
	if err != nil {
		return e, err
	}
	origins, splitGoals, missing := reviewRequirements(events)
	if missing {
		e.policy = append(e.policy, "missing_request")
	}
	messages, err := listRouterUserMessages(ctx, store.db, task.ID)
	if err != nil {
		return e, err
	}
	requests := []string{task.Name, latestUserMessageBody(ctx, store, task.ID)}
	requests = append(requests, origins...)
	for _, v := range messages {
		requests = append(requests, v.Body)
	}
	for _, req := range slices.Concat(requests, splitGoals) {
		if projectExplicitReviewDemand(req) || ownerSensitiveChange(req) {
			e.policy = append(e.policy, "independent_review_required")
			break
		}
	}
	nodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return e, err
	}
	var outputs []any
	worktrees, err := ownerRunNodeWorktreeClues(ctx, store, task, run, nodes)
	if err != nil {
		return e, err
	}
	for _, n := range run.Graph.Nodes {
		if prompt, ok := n.Params["prompt"].(string); ok && (projectExplicitReviewDemand(prompt) || ownerSensitiveChange(prompt)) {
			e.policy = append(e.policy, "workflow_review_required")
		}
		if _, ok := n.Params["project_check_report"]; ok {
			state, err := store.ProjectCutover().ResolveTask(ctx, task.RootID, task.ID)
			if err != nil {
				return e, err
			}
			check, err := svc.inspectProjectCheck(ctx, task.RootID, state.Binding.ProjectID, task.ID, run.ID, n.ID)
			if err != nil || check.Result != "reported_pass" {
				e.policy = append(e.policy, "verification_incomplete")
			}
			outputs = append(outputs, []any{n.ID, check.ReportPath, check.ReportSHA256, check.Result, check.Tests, check.Failures, check.Errors, check.Skipped})
		}
	}
	e.reviews, err = ownerReviewHistory(ctx, store, task.ID, run.ID)
	if err != nil {
		return e, err
	}
	for _, n := range nodes {
		outputs = append(outputs, []any{n.ID, n.NodeID, n.ExecutionGen, n.Status, n.Output})
		if n.WorktreePath != "" && filepath.Clean(n.WorktreePath) != filepath.Clean(path) {
			merge := e.closedNodeMerge(ctx, store, task, run, n)
			if merge == "" {
				e.policy = append(e.policy, "separate_node_workspace")
			} else {
				outputs = append(outputs, map[string]string{"node_run_id": n.ID, "worktree_id": n.WorktreeID, "branch": n.WorktreeBranch, "closed_merge": merge, "path_digest": projectIntakeDigest(n.WorktreePath)})
			}
		}
	}
	saved, err := store.ListAcceptanceItems(ctx, task.ID, run.ID)
	if err != nil {
		return e, err
	}
	if len(e.reviews) == 0 {
		e.policy = append(e.policy, "no_review")
	}
	var signals []string
	summaries := slices.Clone(e.reviews)
	passedCoverage := e.currentPassedCoverage(ctx, store, task, run)
	for i, r := range summaries {
		summaries[i].Baseline.Root = ""
		signals = append(signals, reviewDisplayState(task.RootID, r))
		if r.Status == "unknown" && i < len(summaries)-1 && len(r.Findings) == 0 && passedCoverage {
			if _, active := runningProjectDeliveryReviews.Load(task.RootID + "\x00" + r.ActionID); !active {
				continue
			}
		}
		if r.Status != "passed" && !ownerToolFailure(r) {
			e.policy = append(e.policy, reviewDisplayState(task.RootID, r))
		}
	}
	meta := map[string]any{"requirements": requests, "completion": run.Graph.Completion, "nodes": outputs, "node_worktrees": worktrees, "reviews": summaries, "review_states": signals, "files": e.files, "documents": e.reports, "omitted_documents": e.omittedDocuments}
	if len(splitGoals) > 0 {
		meta["task_delivery_goals"] = splitGoals
		meta["task_scope_guidance"] = projectSplitGuidance
	}
	e.digest = projectIntakeDigest([]any{binding, task.RootID, task.ID, run.ID, run.Revision, run.GraphHash, run.IntegrationBranch, e.baseline, e.branch, e.fork, meta, e.reviews, patch})
	meta["registered"] = saved
	meta["previous_decision"] = prior.decision
	raw, err := json.Marshal(meta)
	if err != nil {
		return e, err
	}
	body, redacted := redactRouterReadContent(string(raw) + "\n" + patch)
	if redacted {
		e.policy = append(e.policy, "redacted_evidence")
	}
	e.body = body
	e.snapshot = projectIntakeDigest([]any{e.digest, saved, prior.action, e.policy})
	return e, nil
}

func (e *ownerEvidence) readPatch(ctx context.Context, target *routerReadTarget) (string, error) {
	path := target.root
	raw, err := ownerGitOutput(ctx, path, "diff", "--no-ext-diff", "--no-textconv", "--raw", "-z", "--no-renames", e.fork, e.baseline.Commit, "--")
	if err != nil || !utf8.Valid(raw) {
		return "", errors.New("project delivery: inaccessible diff")
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) < 3 || len(parts)%2 != 1 || parts[len(parts)-1] != "" {
		return "", errors.New("project delivery: incomplete range")
	}
	for i := 0; i+1 < len(parts); i += 2 {
		mode, name := strings.Fields(parts[i]), parts[i+1]
		if len(mode) != 5 || !slices.Contains([]string{":100644", ":000000"}, mode[0]) || !slices.Contains([]string{"100644", "000000"}, mode[1]) {
			return "", errors.New("project delivery: non-regular files require separate review")
		}
		deleted := mode[1] == "000000"
		resolved, err := target.resolvePath(name, routerReadResolveOptions{requireRegular: !deleted, allowMissingFinal: deleted})
		if err != nil || resolved.Rel != name {
			return "", ErrRouterReadSensitive
		}
		if (!projectRoutineDocRef(name) || ownerCodeDisguisedAsDocument(name)) && !slices.Contains(e.policy, "independent_review_required") {
			e.policy = append(e.policy, "independent_review_required")
		}
		if deleted {
			e.policy = append(e.policy, "deleted_file")
			continue
		}
		e.files = append(e.files, name)
	}
	// Diff the entire range once, including deletions. Only explicitly
	// omitted reports are excluded, with literal Git pathspecs.
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--full-index", "--text", e.fork, e.baseline.Commit, "--"}
	e.reports = map[string]string{}
	remaining := 2 << 20
	for _, name := range e.files {
		if !projectRoutineDocRef(name) {
			continue
		}
		ref := e.baseline.Commit + ":" + name
		rawSize, sizeErr := ownerGitOutput(ctx, path, "cat-file", "-s", ref)
		size, parseErr := strconv.ParseInt(strings.TrimSpace(string(rawSize)), 10, 64)
		if sizeErr != nil || parseErr != nil || size < 0 {
			return "", errors.New("project delivery: verification document size unavailable")
		}
		if size > 256<<10 || size > int64(remaining) {
			args = append(args, ":(exclude,literal)"+name)
			e.omittedDocuments = append(e.omittedDocuments, name)
			continue
		}
		doc, docErr := ownerGitOutput(ctx, path, "cat-file", "blob", ref)
		if docErr != nil || int64(len(doc)) != size || !utf8.Valid(doc) || bytes.IndexByte(doc, 0) >= 0 {
			return "", errors.New("project delivery: verification document unavailable")
		}
		if ownerDocumentLooksLikeCode(doc) && !slices.Contains(e.policy, "independent_review_required") {
			e.policy = append(e.policy, "independent_review_required")
		}
		e.reports[name] = string(doc)
		remaining -= len(doc)
	}
	if len(e.omittedDocuments) > 0 {
		e.policy = append(e.policy, "long_document_requires_targeted_read")
	}
	patch, err := ownerGitOutput(ctx, path, args...)
	if err != nil || !utf8.Valid(patch) || bytes.IndexByte(patch, 0) >= 0 || len(patch) > remaining {
		return "", errors.New("project delivery: full text diff unavailable")
	}
	diff := string(patch)
	if ownerSensitiveChange(diff) {
		e.policy = append(e.policy, "sensitive_change")
	}
	return diff, nil
}

// Preserve trailing whitespace in the patch and cap the subprocess output
// before materializing it in the tool response.
func ownerGitOutput(ctx context.Context, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", path, "-c", "core.fsmonitor=false", "--no-optional-locks"}, args...)...)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	var buf bytes.Buffer
	cmd.Stdout = &projectCheckBoundedWriter{out: &buf, remaining: 2 << 20}
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func ownerSensitiveChange(text string) bool {
	text = strings.ToLower(text)
	for _, term := range []string{"权限", "密钥", "认证", "鉴权", "审批", "支付", "迁移", "删除数据", "停服", "高风险", "部署", "auth", "password", "secret", "token", "permission", "security", "deploy", "migration", "billing", "payment", "credential", "approval", "production", "chmod", "drop table", "delete from", "private key", "access control", "high risk", "sudo "} {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// The action pilot does not grant read access. Resolve the live read mandate
// again on approval and completion, without trusting a caller-supplied actor.
func ownerReadBinding(ctx context.Context, svc *Service, store *TaskStore, task Task) (string, *routerReadTarget, error) {
	state, err := store.ProjectCutover().ResolveTask(ctx, task.RootID, task.ID)
	if err != nil || state.Owner != ProjectCutoverSideProject || state.Phase != ProjectCutoverPhaseActive {
		return "", nil, ErrProjectActionNotAuthorized
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return "", nil, err
	}
	grant := svc.projectDialogReadGrant()
	source := svc.projectDialogReadGrantSource()
	if source != nil {
		grant, err = source.ResolveProjectDialogReadGrant(ctx, svc.projectDialogReadGrantRequest(main, store.root.RootPath))
		if err != nil {
			return "", nil, err
		}
	}
	pilot := svc.taskPilot(task.RootID, task.ID)
	if grant == nil || !projectDialogReadGrantMatches(*grant, main.ProjectID, main.Ref) || pilot == nil || pilot.CutoverGeneration != state.Generation || filepath.Clean(grant.RootPath) != filepath.Clean(store.root.RootPath) {
		return "", nil, ErrRouterReadUnauthorized
	}
	binding := []any{main.Ref, main.OwnerID, grant.ActorID, state.Generation, grant.MandateGeneration, grant.ExpiresAt}
	if pilot.ActorID != grant.ActorID {
		// A local owner reads as project-main but binds tasks as the workspace
		// account. Only the same live source can attest to both identities.
		owners, ok := source.(projectOwnerAccessSource)
		if !ok || !grant.WorkspaceOwner || !grant.ExpiresAt.IsZero() ||
			grant.ActorID != main.OwnerID || main.OwnerID != ProjectMainContextKey ||
			grant.RootID != main.RootID || grant.Revision != main.Ref.Revision ||
			pilot.injected || pilot.ownerRevision <= 0 || !pilot.ExpiresAt.IsZero() ||
			pilot.ActorID != svc.ApprovalUser() || !owners.ProjectOwnerAccess(ctx, main, pilot.ActorID) {
			return "", nil, ErrRouterReadUnauthorized
		}
		binding = append(binding, pilot.ActorID, pilot.ownerRevision)
	}
	b := RouterReadBoundary{Capability: grant.Capability, Authorization: RouterReadAuthorization{Authorized: true, ActorID: grant.ActorID, ProjectID: main.ProjectID, RootID: task.RootID, RootPath: grant.RootPath, ExpiresAt: grant.ExpiresAt}}
	target, err := b.authorizeProjectRoot()
	if err != nil {
		return "", nil, err
	}
	return projectIntakeDigest(binding), target, nil
}

// A replacement review covers every changed file and is bound to the current
// inputs and Git baseline. Historical receipts remain in the evidence digest.
func (e *ownerEvidence) currentPassedCoverage(ctx context.Context, store *TaskStore, task Task, run *Runflow) bool {
	if len(e.reviews) == 0 || slices.Contains(e.policy, "deleted_file") {
		return false
	}
	r := e.reviews[len(e.reviews)-1]
	if _, active := runningProjectDeliveryReviews.Load(task.RootID + "\x00" + r.ActionID); active {
		return false
	}
	b := r.Baseline
	if r.Status != "passed" || r.TaskID != task.ID || r.RunID != run.ID || r.RunRevision != run.Revision || r.GraphHash != run.GraphHash ||
		!b.Git || b.Dirty || b.Root != e.baseline.Root || b.Commit != e.baseline.Commit || b.Inputs == "" || b.NonfileDigest != "" || b.DirectDigest != "" ||
		verifyProjectReviewInputs(ctx, store, task, run, b) != nil || VerifyProjectDeliveryBaseline(ctx, e.baseline.Root, b) != nil {
		return false
	}
	var all []AcceptanceItemInput
	for _, name := range e.files {
		if b.Scope != "" && !projectScopeContains(b, name) {
			return false
		}
		all = append(all, AcceptanceItemInput{EvidenceClass: AcceptanceArtifact, EvidenceRef: name})
	}
	return verifyReviewedArtifacts(ctx, store, r, run, all) == nil
}

// A closed node is accepted only with a proven merge and either a complete
// current review or a narrowly classified tool failure for owner adjudication.
func (e *ownerEvidence) closedNodeMerge(ctx context.Context, store *TaskStore, task Task, run *Runflow, n RunflowNode) string {
	if len(e.reviews) == 0 || n.RunID != run.ID || n.Status != RunflowNodeSuccess || n.WorktreeID == "" || n.WorktreeBranch == "" || !filepath.IsAbs(n.WorktreePath) ||
		e.branch != "refs/heads/"+strings.TrimPrefix(run.IntegrationBranch, "refs/heads/") || slices.Contains(e.policy, "deleted_file") {
		return ""
	}
	if !e.currentPassedCoverage(ctx, store, task, run) && !ownerToolFailure(e.reviews[len(e.reviews)-1]) {
		return ""
	}
	entry, err := store.GetWorktreeEntry(ctx, task.ID, n.WorktreeID)
	if err != nil || entry.RunflowNodeID != n.ID || entry.Path != n.WorktreePath || entry.Branch != n.WorktreeBranch ||
		entry.State != WorktreeStateClosed || entry.MergedCommit == "" || len(entry.ConflictFiles) > 0 || entry.ConflictOutput != "" {
		return ""
	}
	receipt, _ := n.Output["worktree"].(map[string]any)
	if receipt["merged"] != true || receipt["commit"] != entry.MergedCommit || receipt["close_error"] != nil || receipt["conflict_files"] != nil {
		return ""
	}
	return e.deliveryMerge(ctx, entry)
}

// gitview.MergeBranch records git log --oneline, often with an abbreviated
// object ID. Resolve it unambiguously and require the recorded --no-ff merge
// on this delivery's first-parent chain, not on a sibling or pre-fork branch.
func (e *ownerEvidence) deliveryMerge(ctx context.Context, entry WorktreeEntry) string {
	short, subject, _ := strings.Cut(entry.MergedCommit, " ")
	if len(short) < 4 || len(short) > len(e.baseline.Commit) || strings.Trim(short, "0123456789abcdef") != "" {
		return ""
	}
	want := "Merge branch '" + entry.Branch + "'"
	if subject != "" && subject != want {
		return ""
	}
	root := e.baseline.Root
	raw, err := projectBaselineGit(ctx, root, "rev-parse", "--disambiguate="+short)
	if err != nil || len(raw) != len(e.baseline.Commit) {
		return ""
	}
	merge := string(raw)
	history, err := ownerGitOutput(ctx, root, "log", "--first-parent", "--merges", "--format=%H", e.fork+".."+e.baseline.Commit)
	if err != nil || !slices.Contains(strings.Fields(string(history)), merge) {
		return ""
	}
	details, err := projectBaselineGit(ctx, root, "show", "-s", "--format=%P%n%s", merge)
	parents, title, ok := strings.Cut(string(details), "\n")
	ids := strings.Fields(parents)
	if err != nil || !ok || title != want || len(ids) != 2 {
		return ""
	}
	// A remaining branch must still point at the merged tip and be unused.
	source := "refs/heads/" + entry.Branch
	tip, err := projectBaselineGit(ctx, root, "for-each-ref", "--format=%(objectname)", source)
	if err != nil || len(tip) > 0 && string(tip) != ids[1] {
		return ""
	}
	trees, err := ownerGitOutput(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return ""
	}
	for _, field := range strings.Split(string(trees), "\x00") {
		if field == "branch "+source || field == "worktree "+filepath.ToSlash(filepath.Clean(entry.Path)) {
			return ""
		}
	}
	return merge
}
