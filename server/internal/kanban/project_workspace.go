package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ProjectPlan versions are scoped to a particular authoritative project binding.
type ProjectPlan struct {
	Goal      string `json:"goal"`
	Stage     string `json:"stage"`
	Roadmap   string `json:"roadmap"`
	UseRouter bool   `json:"use_router"`
	Version   int64  `json:"version"`
}

func (s *TaskStore) ProjectPlan(ctx context.Context, c ProjectContext) (ProjectPlan, error) {
	var p ProjectPlan
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_workspace_plans (
 project_id TEXT NOT NULL, root_instance TEXT NOT NULL, revision INTEGER NOT NULL,
 version INTEGER NOT NULL, goal TEXT NOT NULL, stage TEXT NOT NULL, roadmap TEXT NOT NULL,
 use_router INTEGER NOT NULL, PRIMARY KEY(project_id,root_instance,revision,version))`)
	if err != nil {
		return p, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT goal,stage,roadmap,use_router,version FROM project_workspace_plans
 WHERE project_id=? AND root_instance=? AND revision=? ORDER BY version DESC LIMIT 1`, c.ProjectID, c.RootInstance, c.Revision).Scan(&p.Goal, &p.Stage, &p.Roadmap, &p.UseRouter, &p.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	return p, err
}

// SaveProjectPlan retains previous revisions. Two writers with the same base
// cannot both insert the next revision.
func (s *TaskStore) SaveProjectPlan(ctx context.Context, c ProjectContext, p ProjectPlan) error {
	if len(p.Goal) > 4096 || len(p.Stage) > 512 || len(p.Roadmap) > 12288 {
		return errors.New("project plan too large")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_workspace_plans
 (project_id,root_instance,revision,version,goal,stage,roadmap,use_router)
 VALUES(?,?,?,?,?,?,?,?)`, c.ProjectID, c.RootInstance, c.Revision, p.Version+1, strings.TrimSpace(p.Goal), strings.TrimSpace(p.Stage), strings.TrimSpace(p.Roadmap), p.UseRouter)
	return err
}

func (p ProjectPlan) background() string {
	if p.Goal == "" && p.Stage == "" && p.Roadmap == "" {
		return ""
	}
	return fmt.Sprintf("项目目标 %s\n当前阶段 %s\n路线图\n%s", p.Goal, p.Stage, p.Roadmap)
}

type WorkspaceExchange struct {
	AnsweredAt string    `json:"answered_at,omitempty"`
	ID         string    `json:"id"`
	Body       string    `json:"body"`
	State      string    `json:"state"`
	Answer     string    `json:"answer,omitempty"`
	At         time.Time `json:"at"`
	Sequence   int64     `json:"seq"`
}

// WorkspaceHistory reads user messages and verified answers in a single
// snapshot, never the raw agent transcript or unverified reply projection.
func (s *Service) WorkspaceHistory(ctx context.Context, c ProjectContext, before int64) ([]WorkspaceExchange, string, error) {
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return nil, "", err
	}
	if err = ensureProjectDialogSchema(ctx, store.db); err != nil {
		return nil, "", err
	}
	inbox := store.ProjectInbox()
	if err = inbox.ensureSchema(); err != nil {
		return nil, "", err
	}
	if err = routerReplyLedgerForDB(store.db).ensureSchema(ctx); err != nil {
		return nil, "", err
	}
	active, stopID := "", ""
	if turn := s.workspaceTurn(c); turn != nil {
		active = turn.TurnID
	}
	items := []WorkspaceExchange{}
	err = inbox.runTx(ctx, func(tx *sql.Tx) error {
		items = items[:0]
		rows, err := tx.QueryContext(ctx, projectDialogSelect+` WHERE root_id=? AND project_id=? AND context_key=? AND origin=? AND (?=0 OR seq<?) ORDER BY seq DESC LIMIT 30`, c.RootID, c.ProjectID, c.ContextKey, ProjectDialogOriginUser, before, before)
		if err != nil {
			return err
		}
		defer rows.Close()
		var msgs []ProjectDialogMessage
		for rows.Next() {
			msg, err := scanProjectDialogMessage(rows)
			if err != nil {
				return err
			}
			msgs = append(msgs, msg)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		for i := len(msgs) - 1; i >= 0; i-- {
			msg := msgs[i]
			out := ProjectDialogResult{MessageID: msg.ID}
			if err = s.loadProjectDialogResult(ctx, tx, c, &out); err != nil {
				if out.stopped {
					items = append(items, WorkspaceExchange{ID: msg.ID, Sequence: msg.Sequence, Body: msg.Body, State: "stopped", At: msg.CreatedAt})
					continue
				}
				if errors.Is(err, ErrProjectDialogResultTargetMismatch) || errors.Is(err, ErrProjectInboxRevoked) {
					continue
				}
				if !errors.Is(err, ErrProjectDialogResultEvidenceMissing) && !errors.Is(err, ErrProjectDialogResultNotFound) {
					return err
				}
				items = append(items, WorkspaceExchange{ID: msg.ID, Sequence: msg.Sequence, State: "unverified", At: msg.CreatedAt})
				continue
			}
			items = append(items, WorkspaceExchange{ID: msg.ID, Sequence: msg.Sequence, Body: msg.Body, State: string(out.State), Answer: out.Body, AnsweredAt: out.answeredAt, At: msg.CreatedAt})
		}
		stopID, err = workspaceStopTarget(ctx, tx, c, active)
		return err
	})
	return items, stopID, err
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
		Goal    string `json:"goal"`
		Stage   string `json:"stage"`
		Roadmap string `json:"roadmap"`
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
	p := ProjectPlan{Goal: strings.TrimSpace(raw.Goal), Stage: strings.TrimSpace(raw.Stage), Roadmap: strings.TrimSpace(raw.Roadmap)}
	visible := strings.TrimSpace(text[:i])
	if visible == "" || p.Goal == "" || len(p.Goal) > 4096 || len(p.Stage) > 512 || len(p.Roadmap) > 12288 {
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
		useRouter = base.UseRouter
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_workspace_plans(project_id,root_instance,revision,version,goal,stage,roadmap,use_router) VALUES(?,?,?,?,?,?,?,?)`, c.ProjectID, c.RootInstance, c.Revision, version+1, p.Goal, p.Stage, p.Roadmap, useRouter)
	return err == nil, err
}
