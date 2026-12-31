package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// ProjectPlan versions are scoped to a particular authoritative project binding.
type ProjectPlanEntry struct {
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
}

type ProjectPlan struct {
	Goals   []ProjectPlanEntry `json:"goals,omitempty"`
	Stages  []ProjectPlanEntry `json:"stages,omitempty"`
	Goal    string             `json:"goal"`
	Stage   string             `json:"stage"`
	Roadmap string             `json:"roadmap"`
	Version int64              `json:"version"`
}

func (s *TaskStore) ProjectPlan(ctx context.Context, c ProjectContext) (ProjectPlan, error) {
	var p ProjectPlan
	if err := s.ensureProjectPlanSchema(ctx); err != nil {
		return p, err
	}
	var err error
	err = s.db.QueryRowContext(ctx, `SELECT goal,stage,roadmap,version FROM project_workspace_plans
 WHERE project_id=? AND root_instance=? AND revision=? ORDER BY version DESC LIMIT 1`, c.ProjectID, c.RootInstance, c.Revision).Scan(&p.Goal, &p.Stage, &p.Roadmap, &p.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	var goals, stages string
	err = s.db.QueryRowContext(ctx, `SELECT goals,stages FROM project_workspace_plan_items WHERE project_id=? AND root_instance=? AND revision=? AND version=?`, c.ProjectID, c.RootInstance, c.Revision, p.Version).Scan(&goals, &stages)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	if err == nil {
		if json.Unmarshal([]byte(goals), &p.Goals) != nil || json.Unmarshal([]byte(stages), &p.Stages) != nil {
			return p, errors.New("invalid project plan items")
		}
	}
	p.normalize()
	return p, nil
}

func (p *ProjectPlan) normalize() {
	if len(p.Goals) == 0 && strings.TrimSpace(p.Goal) != "" {
		p.Goals = []ProjectPlanEntry{{Title: strings.TrimSpace(p.Goal)}}
	}
	if len(p.Stages) == 0 && strings.TrimSpace(p.Stage) != "" {
		p.Stages = []ProjectPlanEntry{{Title: strings.TrimSpace(p.Stage)}}
	}
	if len(p.Goals) > 0 {
		p.Goal = strings.TrimSpace(p.Goals[0].Title)
	}
	if len(p.Stages) > 0 {
		p.Stage = strings.TrimSpace(p.Stages[0].Title)
	}
}

func (p ProjectPlan) validate() error {
	if len(p.Goals) > 100 || len(p.Stages) > 100 || len(p.Goal) > 4096 || len(p.Stage) > 512 || len(p.Roadmap) > 12288 {
		return errors.New("project plan too large")
	}
	for _, entries := range [][]ProjectPlanEntry{p.Goals, p.Stages} {
		for _, e := range entries {
			if strings.TrimSpace(e.Title) == "" || len(e.Title) > 4096 || len(e.Status) > 512 {
				return errors.New("invalid project plan entry")
			}
		}
	}
	return nil
}

func saveProjectPlanItems(ctx context.Context, tx *sql.Tx, c ProjectContext, p ProjectPlan, version int64) error {
	goals, err := json.Marshal(p.Goals)
	if err != nil {
		return err
	}
	stages, err := json.Marshal(p.Stages)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_workspace_plan_items(project_id,root_instance,revision,version,goals,stages) VALUES(?,?,?,?,?,?)`, c.ProjectID, c.RootInstance, c.Revision, version, string(goals), string(stages))
	return err
}

// ensureProjectPlanSchema retries failed initialization and avoids DDL on polling reads.
func (s *TaskStore) ensureProjectPlanSchema(ctx context.Context) error {
	s.planSchemaMu.Lock()
	defer s.planSchemaMu.Unlock()
	if s.planSchemaReady {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_workspace_plans (
 project_id TEXT NOT NULL, root_instance TEXT NOT NULL, revision INTEGER NOT NULL,
 version INTEGER NOT NULL, goal TEXT NOT NULL, stage TEXT NOT NULL, roadmap TEXT NOT NULL,
 use_router INTEGER NOT NULL, PRIMARY KEY(project_id,root_instance,revision,version))`)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_workspace_plan_items (project_id TEXT NOT NULL, root_instance TEXT NOT NULL, revision INTEGER NOT NULL, version INTEGER NOT NULL, goals TEXT NOT NULL, stages TEXT NOT NULL, PRIMARY KEY(project_id,root_instance,revision,version))`)
	if err != nil {
		return err
	}
	s.planSchemaReady = true
	return nil
}

// SaveProjectPlan retains previous revisions. Two writers with the same base
// cannot both insert the next revision.
func (s *TaskStore) SaveProjectPlan(ctx context.Context, c ProjectContext, p ProjectPlan) error {
	if err := s.ensureProjectPlanSchema(ctx); err != nil {
		return err
	}
	p.normalize()
	if err := p.validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO project_workspace_plans (project_id,root_instance,revision,version,goal,stage,roadmap,use_router) VALUES(?,?,?,?,?,?,?,?)`, c.ProjectID, c.RootInstance, c.Revision, p.Version+1, strings.TrimSpace(p.Goal), strings.TrimSpace(p.Stage), strings.TrimSpace(p.Roadmap), true)
	if err != nil {
		return err
	}
	if err = saveProjectPlanItems(ctx, tx, c, p, p.Version+1); err != nil {
		return err
	}
	return tx.Commit()
}

func (p ProjectPlan) background() string {
	if p.Goal == "" && p.Stage == "" && p.Roadmap == "" {
		return ""
	}
	p.normalize()
	format := func(entries []ProjectPlanEntry) string {
		values := make([]string, 0, len(entries))
		for _, e := range entries {
			v := e.Title
			if e.Status != "" {
				v += " (" + e.Status + ")"
			}
			values = append(values, v)
		}
		return strings.Join(values, "；")
	}
	return fmt.Sprintf("项目目标 %s\n当前阶段 %s\n路线图\n%s", format(p.Goals), format(p.Stages), p.Roadmap)
}

type WorkspaceExchange struct {
	Kind        string    `json:"kind,omitempty"`
	Phase       string    `json:"phase,omitempty"`
	StartedAt   string    `json:"started_at,omitempty"`
	FailureCode string    `json:"failure_code,omitempty"`
	AnsweredAt  string    `json:"answered_at,omitempty"`
	ID          string    `json:"id"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	Answer      string    `json:"answer,omitempty"`
	At          time.Time `json:"at"`
	Sequence    int64     `json:"seq"`
}

type WorkspacePage struct {
	ReplyPending  bool                `json:"reply_pending"`
	Messages      []WorkspaceExchange `json:"messages"`
	NextBefore    int64               `json:"next_before"`
	StopMessageID string              `json:"stop_message_id"`
	InternalTurn  bool                `json:"internal_turn,omitempty"`
}

// WorkspaceHistory retains the message and stop-target contract for non-HTTP callers.
func (s *Service) WorkspaceHistory(ctx context.Context, c ProjectContext, before int64) ([]WorkspaceExchange, string, error) {
	page, err := s.WorkspaceChatPage(ctx, c, before)
	return page.Messages, page.StopMessageID, err
}

// The pilot and task queue both use user_input for delivery. Neither is a
// project chat turn. Keep legacy direct inputs without source or timeline.
const workspaceChatInput = `origin=? AND source NOT IN ('pilot','task_wake')
 AND timeline NOT IN ('task-instruction','task_wake')`

// WorkspaceChatPage pages over visible turns, including their verified replies,
// in one snapshot. Internal traffic never consumes a slot or a cursor.
func (s *Service) WorkspaceChatPage(ctx context.Context, c ProjectContext, before int64) (WorkspacePage, error) {
	var page WorkspacePage
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return page, err
	}
	if err = ensureProjectDialogSchema(ctx, store.db); err != nil {
		return page, err
	}
	inbox := store.ProjectInbox()
	if err = inbox.ensureSchema(); err != nil {
		return page, err
	}
	if err = routerReplyLedgerForDB(store.db).ensureSchema(ctx); err != nil {
		return page, err
	}
	active, phase := s.workspaceReplyPhase(c)
	background := s.workspaceLane(c, true) != nil
	err = inbox.runTx(ctx, func(tx *sql.Tx) error {
		page = WorkspacePage{Messages: []WorkspaceExchange{}}
		stopID, err := workspaceStopTarget(ctx, tx, c, active)
		if err != nil {
			return err
		}
		page.StopMessageID = stopID
		if stopID != "" {
			// Keep the real busy target for model queueing, independently of
			// whether the viewer should show a pending reply.
			if err := tx.QueryRowContext(ctx, `SELECT NOT (`+workspaceChatInput+`),
 EXISTS(SELECT 1 FROM project_inbox_messages WHERE request_id=? AND state='received')
 FROM project_dialog_messages WHERE id=?`, ProjectDialogOriginUser, projectDialogInboxRequestID(stopID), stopID).Scan(&page.InternalTurn, &page.ReplyPending); err != nil {
				return err
			}
		}
		if !page.InternalTurn && stopID != "" && active == projectDialogInboxRequestID(stopID) {
			page.ReplyPending = true
		}
		if background && !page.ReplyPending && active == "" {
			page.InternalTurn = true
		}
		rows, err := tx.QueryContext(ctx, projectDialogSelect+` WHERE root_id=? AND project_id=? AND context_key=?
 AND (`+workspaceChatInput+` OR (`+visibleDelivery+`))
 AND (?=0 OR seq<?) ORDER BY seq DESC`,
			c.RootID, c.ProjectID, c.ContextKey, ProjectDialogOriginUser, projectDeliveryOrigin, deliverySource(c), c.OwnerID, c.SessionKey, c.Revision, before, before)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			msg, err := scanProjectDialogMessage(rows)
			if err != nil {
				return err
			}
			item := WorkspaceExchange{ID: msg.ID, Sequence: msg.Sequence, At: msg.CreatedAt, Body: msg.Body}
			if msg.Origin == projectDeliveryOrigin {
				item.Kind, item.Body, item.Answer, item.AnsweredAt, item.State = "delivery", "", msg.Body, msg.CreatedAt.Format(time.RFC3339Nano), "processed"
			} else {
				out := ProjectDialogResult{MessageID: msg.ID}
				err = s.loadProjectDialogResult(ctx, tx, c, &out)
				switch {
				case err == nil:
					item.State, item.Answer, item.AnsweredAt = string(out.State), out.Body, out.answeredAt
				case out.failureCode != "":
					item.State, item.Phase, item.FailureCode = "failed", "failed", out.failureCode
				case out.stopped:
					item.State = "stopped"
				case errors.Is(err, ErrProjectDialogResultTargetMismatch), errors.Is(err, ErrProjectInboxRevoked):
					continue
				case errors.Is(err, ErrProjectDialogResultEvidenceMissing), errors.Is(err, ErrProjectDialogResultNotFound):
					item.State, item.Body = "unverified", ""
				default:
					return err
				}
				item.setDispatchPhase(out, active, phase)
				if item.Phase == "unknown" {
					item.FailureCode = out.failureCode
					if item.FailureCode == "" {
						item.FailureCode = previousAdmissionHint(ctx, tx, c, item.ID)
					}
				}
			}
			// Look ahead by one eligible turn. Revoked or stale bindings
			// cannot truncate a page or strand the cursor.
			if len(page.Messages) == 30 {
				page.NextBefore = page.Messages[len(page.Messages)-1].Sequence
				break
			}
			page.Messages = append(page.Messages, item)
		}
		slices.Reverse(page.Messages)
		return rows.Err()
	})
	return page, err
}

func (s *Service) ProjectPilotOccupied(rootID string) bool {
	return s.projectDialogActionPilot(rootID) != nil
}

// projectPlanTail is an optional, strictly delimited projection of the conversation.
// The entire plan is replaced only when the starting version is still current.
func projectPlanTail(text string) (string, ProjectPlan, bool) {
	const marker = "\n<project-workspace-plan>\n"
	const end = "\n</project-workspace-plan>"
	i := strings.LastIndex(text, marker)
	if i < 0 || !strings.HasSuffix(strings.TrimSpace(text), end) {
		return text, ProjectPlan{}, false
	}
	body := strings.TrimSpace(text[i+len(marker):])
	body = strings.TrimSuffix(body, end)
	var raw struct {
		Goals   []ProjectPlanEntry `json:"goals"`
		Stages  []ProjectPlanEntry `json:"stages"`
		Goal    string             `json:"goal"`
		Stage   string             `json:"stage"`
		Roadmap string             `json:"roadmap"`
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&raw) != nil {
		return text, ProjectPlan{}, false
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return text, ProjectPlan{}, false
	}
	p := ProjectPlan{Goals: raw.Goals, Stages: raw.Stages, Goal: strings.TrimSpace(raw.Goal), Stage: strings.TrimSpace(raw.Stage), Roadmap: strings.TrimSpace(raw.Roadmap)}
	p.normalize()
	visible := strings.TrimSpace(text[:i])
	if visible == "" || (p.Goal == "" && p.Stage == "" && p.Roadmap == "") || p.validate() != nil {
		return text, ProjectPlan{}, false
	}
	return visible, p, true
}

func saveDialogPlanTx(ctx context.Context, tx *sql.Tx, c ProjectContext, base ProjectPlan, p ProjectPlan) (bool, error) {
	var version int64
	var useRouter bool
	err := tx.QueryRowContext(ctx, `SELECT version,use_router FROM project_workspace_plans WHERE project_id=? AND root_instance=? AND revision=? ORDER BY version DESC LIMIT 1`, c.ProjectID, c.RootInstance, c.Revision).Scan(&version, &useRouter)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if version != base.Version {
		return false, nil
	}
	if version == 0 {
		useRouter = true
	}
	if len(p.Goals) == 0 && p.Goal == "" {
		p.Goals = base.Goals
		p.Goal = base.Goal
	}
	if len(p.Stages) == 0 && p.Stage == "" {
		p.Stages = base.Stages
		p.Stage = base.Stage
	}
	if p.Roadmap == "" {
		p.Roadmap = base.Roadmap
	}
	p.normalize()
	if p.validate() != nil {
		return false, errors.New("invalid project plan")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_workspace_plans(project_id,root_instance,revision,version,goal,stage,roadmap,use_router) VALUES(?,?,?,?,?,?,?,?)`, c.ProjectID, c.RootInstance, c.Revision, version+1, p.Goal, p.Stage, p.Roadmap, useRouter)
	if err != nil {
		return false, err
	}
	p.normalize()
	if err = p.validate(); err != nil {
		return false, err
	}
	if err = saveProjectPlanItems(ctx, tx, c, p, version+1); err != nil {
		return false, err
	}
	return true, nil
}
