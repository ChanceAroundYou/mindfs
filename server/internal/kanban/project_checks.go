package kanban

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const projectCheckReportLimit = 1 << 20

// ProjectCheckResult is a snapshot of a Worker-produced report, not an
// independently executed test. The caller must authorize project-main access.
type ProjectCheckResult struct {
	OrdinaryMessageID string                  `json:"ordinary_message_id,omitempty"`
	ApprovedActionID  string                  `json:"approved_action_id"`
	CutoverEffectID   string                  `json:"cutover_effect_id"`
	ProjectGeneration int64                   `json:"project_generation"`
	ProjectID         string                  `json:"project_id"`
	TaskID            string                  `json:"task_id"`
	RunID             string                  `json:"run_id"`
	NodeID            string                  `json:"node_id"`
	SessionKey        string                  `json:"session_key"`
	RunRevision       int                     `json:"run_revision"`
	GraphHash         string                  `json:"graph_hash"`
	ExecutionGen      int64                   `json:"execution_gen"`
	BindingVersion    int64                   `json:"binding_version"`
	NodeStatus        string                  `json:"node_status"`
	ReportPath        string                  `json:"report_path"`
	ReportSHA256      string                  `json:"report_sha256"`
	Untrusted         bool                    `json:"untrusted"`
	Source            string                  `json:"source"`
	Result            string                  `json:"result"`
	Tests             int                     `json:"tests"`
	Failures          int                     `json:"failures"`
	Errors            int                     `json:"errors"`
	Skipped           int                     `json:"skipped"`
	Output            string                  `json:"output,omitempty"`
	OutputTruncated   bool                    `json:"output_truncated,omitempty"`
	TaskBaseline      ProjectDeliveryBaseline `json:"task_baseline"`
	NodeBaseline      ProjectDeliveryBaseline `json:"node_baseline"`
	ObservedAt        string                  `json:"observed_at"`
	Stale             bool                    `json:"stale"`
	StaleReason       string                  `json:"stale_reason,omitempty"`
}

func projectCheckSchema(ctx context.Context, s *TaskStore) error {
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_check_observations(project_id TEXT NOT NULL,task_id TEXT NOT NULL,run_id TEXT NOT NULL,node_id TEXT NOT NULL,result_json TEXT NOT NULL,PRIMARY KEY(project_id,task_id,run_id,node_id))`)
	return err
}

// ObserveProjectCheck reads only the JUnit path fixed by the approved, frozen
// workflow node's project_check_report parameter. It never executes a command.
func (s *Service) ObserveProjectCheck(ctx context.Context, rootID, projectID, taskID, runID, nodeID string) (ProjectCheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := s.inspectProjectCheck(ctx, rootID, projectID, taskID, runID, nodeID)
	if err != nil {
		return ProjectCheckResult{}, err
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectCheckResult{}, err
	}
	if err = projectCheckSchema(ctx, store); err != nil {
		return ProjectCheckResult{}, err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return ProjectCheckResult{}, err
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_check_observations(project_id,task_id,run_id,node_id,result_json) VALUES(?,?,?,?,?) ON CONFLICT(project_id,task_id,run_id,node_id) DO UPDATE SET result_json=excluded.result_json`, projectID, taskID, runID, nodeID, string(raw))
	return result, err
}

// ProjectCheckStatus returns the persisted observation and flags any change to
// its project/run/node, worktrees, commits or report bytes as stale.
func (s *Service) ProjectCheckStatus(ctx context.Context, rootID, projectID, taskID, runID, nodeID string) (ProjectCheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectCheckResult{}, err
	}
	if err = projectCheckSchema(ctx, store); err != nil {
		return ProjectCheckResult{}, err
	}
	// Never expose a stored report after the task leaves this project's control.
	state, err := store.ProjectCutover().ResolveTask(ctx, rootID, taskID)
	if err != nil {
		return ProjectCheckResult{}, err
	}
	if state.Owner != ProjectCutoverSideProject || state.Phase != ProjectCutoverPhaseActive || state.Binding.ProjectID != projectID {
		return ProjectCheckResult{}, errors.New("project check: task is not owned by this project")
	}
	if _, err = store.ProjectCutover().ResolveMain(ctx, state.Binding); err != nil {
		return ProjectCheckResult{}, err
	}
	var raw string
	err = store.db.QueryRowContext(ctx, `SELECT result_json FROM project_check_observations WHERE project_id=? AND task_id=? AND run_id=? AND node_id=?`, projectID, taskID, runID, nodeID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectCheckResult{}, errors.New("project check: no observation")
	}
	if err != nil {
		return ProjectCheckResult{}, err
	}
	var old ProjectCheckResult
	if err = json.Unmarshal([]byte(raw), &old); err != nil {
		return old, err
	}
	current, err := s.inspectProjectCheck(ctx, rootID, projectID, taskID, runID, nodeID)
	if err != nil {
		old.Stale = true
		old.StaleReason = err.Error()
		return old, nil
	}
	if old.OrdinaryMessageID != current.OrdinaryMessageID || old.ApprovedActionID != current.ApprovedActionID || old.CutoverEffectID != current.CutoverEffectID || old.ProjectGeneration != current.ProjectGeneration || old.TaskBaseline != current.TaskBaseline || old.NodeBaseline != current.NodeBaseline || old.ReportSHA256 != current.ReportSHA256 || old.RunRevision != current.RunRevision || old.GraphHash != current.GraphHash || old.BindingVersion != current.BindingVersion || old.ExecutionGen != current.ExecutionGen || old.SessionKey != current.SessionKey || old.NodeStatus != current.NodeStatus || old.ReportPath != current.ReportPath {
		old.Stale = true
		old.StaleReason = "workflow, node, workspace, commit or report changed"
	}
	return old, nil
}

func (s *Service) inspectProjectCheck(ctx context.Context, rootID, projectID, taskID, runID, nodeID string) (ProjectCheckResult, error) {
	fail := func(err error) (ProjectCheckResult, error) { return ProjectCheckResult{}, err }
	store, err := s.taskStore(rootID)
	if err != nil {
		return fail(err)
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, rootID, taskID)
	if err != nil {
		return fail(err)
	}
	if state.Owner != ProjectCutoverSideProject || state.Phase != ProjectCutoverPhaseActive || state.Binding.ProjectID != projectID {
		return fail(errors.New("project check: task is not owned by this project"))
	}
	if _, err = store.ProjectCutover().ResolveMain(ctx, state.Binding); err != nil {
		return fail(err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return fail(err)
	}
	if task.RootID != rootID || task.ArchivedAt != "" {
		return fail(errors.New("project check: task unavailable"))
	}
	run, current, err := s.runflowForTask(ctx, store, taskID)
	if err != nil {
		return fail(err)
	}
	if !current || run == nil || run.ID != runID {
		return fail(errors.New("project check: run is not current"))
	}
	if strings.TrimSpace(run.GraphHash) == "" || WorkflowGraphHash(run.Graph) != run.GraphHash {
		return fail(errors.New("project check: workflow graph does not match approved digest"))
	}
	var actionID, effectID, evidenceJSON string
	ordinaryID, err := s.ordinaryCheckSource(ctx, state, run)
	if err != nil {
		return fail(err)
	}
	if ordinaryID == "" {
		err = store.db.QueryRowContext(ctx, `SELECT a.action_id,c.effect_id,c.evidence_json FROM router_launch_effects e JOIN project_authorized_actions a ON a.action_id=e.decision_id JOIN project_task_cutover_claims c ON c.root_id=a.root_id AND c.task_id=? AND c.run_id=e.run_id AND c.side='project' AND c.state='resolved' AND c.generation=? WHERE e.run_id=? AND e.seq=0 AND e.kind=? AND e.started=1 AND a.project_id=? AND a.node_id=? AND a.root_id=? AND a.root_instance=? AND a.revision=? AND a.scope=? LIMIT 1`, taskID, state.Generation, runID, string(RouterActionRunWorkflow), projectID, state.Binding.Ref.NodeID, rootID, state.Binding.Ref.RootInstance, state.Binding.Ref.Revision, projectActionScopeStartWorkflow).Scan(&actionID, &effectID, &evidenceJSON)
		if errors.Is(err, sql.ErrNoRows) {
			return fail(errors.New("project check: run lacks project-approved workflow provenance"))
		}
		if err != nil {
			return fail(err)
		}
		revoked, err := projectActionRevoked(ctx, store, state.Binding.Ref, actionID)
		if err != nil {
			return fail(err)
		}
		if revoked {
			return fail(errors.New("project check: workflow approval revoked"))
		}
		var evidence projectCutoverExecutionEvidence
		if json.Unmarshal([]byte(evidenceJSON), &evidence) != nil || evidence.Version != cutoverExecutionEvidenceVersion || evidence.EffectID != effectID || evidence.Entrypoint != cutoverExecutionEntryProject || evidence.Side != string(ProjectCutoverSideProject) || evidence.Kind != string(RouterActionRunWorkflow) || evidence.ActionID != actionID || evidence.TaskID != taskID || evidence.RunID != runID || evidence.GraphDigest != run.GraphHash {
			return fail(errors.New("project check: approved workflow digest does not match run"))
		}

	}
	var graphNode *WorkflowNode
	for i := range run.Graph.Nodes {
		if run.Graph.Nodes[i].ID == nodeID {
			if graphNode != nil {
				return fail(errors.New("project check: ambiguous graph node"))
			}
			graphNode = &run.Graph.Nodes[i]
		}
	}
	if graphNode == nil || graphNode.Kind != NodeKindAgent {
		return fail(errors.New("project check: approved agent node required"))
	}
	report, ok := graphNode.Params["project_check_report"].(string)
	report = strings.TrimSpace(report)
	if !ok || report == "" || len(report) > 1024 {
		return fail(errors.New("project check: workflow node has no registered JUnit report"))
	}
	rows, err := store.ListRunflowNodes(ctx, runID)
	if err != nil {
		return fail(err)
	}
	var node *RunflowNode
	for i := range rows {
		if rows[i].NodeID == nodeID {
			if node != nil {
				return fail(errors.New("project check: ambiguous node attempt"))
			}
			node = &rows[i]
		}
	}
	if node == nil || node.LoopPath != "" || strings.TrimSpace(node.SessionKey) == "" || (node.Status != RunflowNodeSuccess && node.Status != RunflowNodeFail) {
		return fail(errors.New("project check: completed worker node required"))
	}
	root, err := s.Roots.GetRoot(rootID)
	if err != nil {
		return fail(err)
	}
	taskPath := strings.TrimSpace(task.WorktreePath)
	if taskPath == "" {
		taskPath = root.RootPath
	}
	nodePath := strings.TrimSpace(node.WorktreePath)
	if nodePath == "" {
		nodePath = taskPath
	}
	taskBase, err := projectCheckBaseline(ctx, taskPath)
	if err != nil {
		return fail(err)
	}
	nodeBase, err := projectCheckBaseline(ctx, nodePath)
	if err != nil {
		return fail(err)
	}
	if !taskBase.Git || !nodeBase.Git || taskBase.Dirty || nodeBase.Dirty || taskBase.Commit != nodeBase.Commit {
		return fail(errors.New("project check: clean matching Git commits required"))
	}
	target, err := resolveRouterReadRoot(&RouterReadBoundary{}, RouterReadAuthorization{RootID: rootID, TaskID: taskID, RootPath: nodePath})
	if err != nil {
		return fail(err)
	}
	p, err := target.resolvePath(report, routerReadResolveOptions{requireRegular: true})
	if err != nil {
		return fail(err)
	}
	f, info, err := openRouterReadBoundFile(p)
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	if info.Size() > projectCheckReportLimit {
		return fail(errors.New("project check: report exceeds size limit"))
	}
	data, err := io.ReadAll(io.LimitReader(f, projectCheckReportLimit+1))
	if err != nil {
		return fail(err)
	}
	if len(data) > projectCheckReportLimit {
		return fail(errors.New("project check: report exceeds size limit"))
	}
	tests, failures, errs, skipped, err := projectCheckJUnit(data)
	if err != nil {
		return fail(err)
	}
	// Recheck both commits and source identity after reading, so the snapshot is
	// not attached to an already changed delivery.
	if err = verifyProjectCheckBaseline(ctx, taskPath, taskBase); err != nil {
		return fail(err)
	}
	if err = verifyProjectCheckBaseline(ctx, nodePath, nodeBase); err != nil {
		return fail(err)
	}
	// Revalidate ownership and execution identity after I/O; a handoff or
	// retry cannot turn a report from an earlier worker into a current receipt.
	latest, err := store.ProjectCutover().ResolveTask(ctx, rootID, taskID)
	if err != nil {
		return fail(err)
	}
	if latest.Owner != ProjectCutoverSideProject || latest.Phase != ProjectCutoverPhaseActive || latest.Generation != state.Generation || latest.Binding != state.Binding {
		return fail(errors.New("project check: ownership changed during observation"))
	}
	if _, err = store.ProjectCutover().ResolveMain(ctx, latest.Binding); err != nil {
		return fail(err)
	}
	if ordinaryID != "" {
		id, err := s.ordinaryCheckSource(ctx, latest, run)
		if err != nil || id != ordinaryID {
			return fail(errors.New("project check: ordinary receipt changed during observation"))
		}
	} else {
		revoked, err := projectActionRevoked(ctx, store, latest.Binding.Ref, actionID)
		if err != nil {
			return fail(err)
		}
		if revoked {
			return fail(errors.New("project check: workflow approval revoked during observation"))
		}
	}
	latestRun, ok, err := s.runflowForTask(ctx, store, taskID)
	if err != nil {
		return fail(err)
	}
	if !ok || latestRun == nil || latestRun.ID != run.ID || latestRun.Revision != run.Revision || latestRun.GraphHash != run.GraphHash {
		return fail(errors.New("project check: run changed during observation"))
	}
	latestTask, err := store.GetTask(ctx, taskID)
	if err != nil {
		return fail(err)
	}
	if latestTask.RootID != task.RootID || latestTask.WorktreePath != task.WorktreePath || latestTask.ArchivedAt != "" {
		return fail(errors.New("project check: task changed during observation"))
	}
	latestNodes, err := store.ListRunflowNodes(ctx, runID)
	if err != nil {
		return fail(err)
	}
	matched := false
	for _, n := range latestNodes {
		if n.NodeID == nodeID {
			if matched || n.ID != node.ID || n.Status != node.Status || n.SessionKey != node.SessionKey || n.WorktreePath != node.WorktreePath || n.BindingVersion != node.BindingVersion || n.ExecutionGen != node.ExecutionGen {
				return fail(errors.New("project check: worker changed during observation"))
			}
			matched = true
		}
	}
	if !matched {
		return fail(errors.New("project check: worker disappeared during observation"))
	}
	sum := sha256.Sum256(data)
	output, _ := redactRouterReadContent(string(data))
	output, truncated := truncateRouterReadContent(output, 16384)
	result := "reported_pass"
	if failures > 0 || errs > 0 || node.Status != RunflowNodeSuccess {
		result = "reported_fail"
	} else if tests == skipped {
		result = "reported_inconclusive"
	}
	return ProjectCheckResult{OrdinaryMessageID: ordinaryID, ApprovedActionID: actionID, CutoverEffectID: effectID, ProjectGeneration: state.Generation, ProjectID: projectID, TaskID: taskID, RunID: runID, NodeID: nodeID, SessionKey: node.SessionKey, RunRevision: run.Revision, GraphHash: run.GraphHash, BindingVersion: node.BindingVersion, ExecutionGen: node.ExecutionGen, NodeStatus: node.Status, ReportPath: p.Rel, ReportSHA256: hex.EncodeToString(sum[:]), Untrusted: true, Source: "worker_report", Result: result, Tests: tests, Failures: failures, Errors: errs, Skipped: skipped, Output: output, OutputTruncated: truncated, TaskBaseline: taskBase, NodeBaseline: nodeBase, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}

func projectCheckJUnit(data []byte) (tests, failures, errs, skipped int, err error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	depth, caseDepth, suiteDepth := 0, 0, 0
	rootSeen := false
	failed, errored, skip := false, false, false
	for {
		tok, e := d.Token()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return 0, 0, 0, 0, fmt.Errorf("project check: invalid JUnit XML: %w", e)
		}
		switch v := tok.(type) {
		case xml.Directive:
			return 0, 0, 0, 0, errors.New("project check: XML directives not allowed")
		case xml.StartElement:
			if depth == 0 && rootSeen {
				return 0, 0, 0, 0, errors.New("project check: multiple XML roots")
			}
			depth++
			if v.Name.Local == "testsuite" {
				suiteDepth++
			}
			if !rootSeen {
				rootSeen = true
				if v.Name.Local != "testsuite" && v.Name.Local != "testsuites" {
					return 0, 0, 0, 0, errors.New("project check: JUnit root required")
				}
			}
			if v.Name.Local == "testcase" {
				if suiteDepth == 0 {
					return 0, 0, 0, 0, errors.New("project check: testcase outside testsuite")
				}
				if caseDepth != 0 {
					return 0, 0, 0, 0, errors.New("project check: nested testcase")
				}
				caseDepth = depth
				failed, errored, skip = false, false, false
			} else if caseDepth > 0 {
				switch v.Name.Local {
				case "failure":
					failed = true
				case "error":
					errored = true
				case "skipped":
					skip = true
				}
			}
		case xml.EndElement:
			if v.Name.Local == "testsuite" {
				suiteDepth--
			}
			if caseDepth > 0 && depth == caseDepth {
				tests++
				if errored {
					errs++
				} else if failed {
					failures++
				} else if skip {
					skipped++
				}
				caseDepth = 0
			}
			depth--
		}
	}
	if !rootSeen || depth != 0 || tests == 0 {
		return 0, 0, 0, 0, errors.New("project check: no complete JUnit testcases")
	}
	return tests, failures, errs, skipped, nil
}

// Disable repository-configured fsmonitor hooks while inspecting untrusted
// workspaces. Only fixed Git inspection subcommands are invoked.
func projectCheckBaseline(ctx context.Context, path string) (ProjectDeliveryBaseline, error) {
	root, err := projectBaselineGit(ctx, path, "-c", "core.fsmonitor=false", "rev-parse", "--show-toplevel")
	if err != nil {
		return ProjectDeliveryBaseline{}, err
	}
	head, err := projectBaselineGit(ctx, path, "-c", "core.fsmonitor=false", "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return ProjectDeliveryBaseline{}, err
	}
	cmd := exec.CommandContext(ctx, "git", "-C", path, "--no-optional-locks", "-c", "core.fsmonitor=false", "status", "--porcelain=v1", "--untracked-files=all")
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	var output bytes.Buffer
	limited := &projectCheckBoundedWriter{out: &output, remaining: 65536}
	cmd.Stdout = limited
	cmd.Stderr = io.Discard
	if err = cmd.Run(); err != nil {
		return ProjectDeliveryBaseline{}, fmt.Errorf("project check: git status: %w", err)
	}
	if limited.remaining == 0 {
		return ProjectDeliveryBaseline{}, errors.New("project check: git status exceeds output limit")
	}
	return ProjectDeliveryBaseline{Git: true, Root: string(root), Commit: string(head), Dirty: output.Len() > 0}, nil
}
func verifyProjectCheckBaseline(ctx context.Context, path string, expected ProjectDeliveryBaseline) error {
	actual, err := projectCheckBaseline(ctx, path)
	if err != nil {
		return err
	}
	if expected.Dirty || actual.Dirty || expected != actual {
		return errors.New("project check: workspace or commit changed")
	}
	return nil
}

type projectCheckBoundedWriter struct {
	out       *bytes.Buffer
	remaining int
}

func (w *projectCheckBoundedWriter) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		n, _ := w.out.Write(p[:w.remaining])
		w.remaining = 0
		return n, errors.New("project check: git status exceeds output limit")
	}
	n, err := w.out.Write(p)
	w.remaining -= n
	return n, err
}
