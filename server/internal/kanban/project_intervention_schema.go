package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const schemaProjectInterventionDDL = `
CREATE TABLE IF NOT EXISTS project_intervention_input_versions (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id)
);
CREATE TABLE IF NOT EXISTS project_direct_interventions (
  intervention_id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  session_key TEXT NOT NULL,
  runflow_id TEXT NOT NULL DEFAULT '',
  runflow_node_id TEXT NOT NULL DEFAULT '',
  node_id TEXT NOT NULL DEFAULT '',
  user_id TEXT NOT NULL,
  source TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('instruction','consultation','stop')),
  binding_version INTEGER NOT NULL DEFAULT 0,
  execution_gen INTEGER NOT NULL DEFAULT 0,
  body_hash TEXT NOT NULL,
  input_version INTEGER NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('pending','observed','judged')),
  control_state TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_project_direct_interventions_task
  ON project_direct_interventions(root_id, task_id, input_version);
CREATE TABLE IF NOT EXISTS project_intervention_router_refs (
  notification_id TEXT PRIMARY KEY,
  intervention_id TEXT NOT NULL UNIQUE,
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  session_key TEXT NOT NULL,
  kind TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','delivered')),
  payload_json TEXT NOT NULL,
  body_hash TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  receipt_json TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  delivered_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_project_intervention_router_refs_state
  ON project_intervention_router_refs(root_id, state, created_at);
`

var projectInterventionSchemaDBs sync.Map

func (s *ProjectInterventionStore) ensureSchema(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("direct intervention: store not initialized")
	}
	if _, ok := projectInterventionSchemaDBs.Load(s.db); ok {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, schemaProjectInterventionDDL); err != nil {
		return fmt.Errorf("direct intervention: ensure schema: %w", err)
	}
	projectInterventionSchemaDBs.Store(s.db, struct{}{})
	return nil
}

func projectInterventionBodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func normalizeDirectInterventionInput(in DirectInterventionInput) (DirectInterventionInput, error) {
	in.InterventionID = strings.TrimSpace(in.InterventionID)
	in.RootID = strings.TrimSpace(in.RootID)
	in.TaskID = strings.TrimSpace(in.TaskID)
	in.SessionKey = strings.TrimSpace(in.SessionKey)
	in.RunflowID = strings.TrimSpace(in.RunflowID)
	in.RunflowNodeID = strings.TrimSpace(in.RunflowNodeID)
	in.NodeID = strings.TrimSpace(in.NodeID)
	in.UserID = strings.TrimSpace(in.UserID)
	in.Source = strings.TrimSpace(in.Source)
	in.Kind = strings.TrimSpace(in.Kind)
	if in.Kind == "" {
		in.Kind = DirectInterventionKindInstruction
	}
	if in.InterventionID == "" || in.RootID == "" || in.TaskID == "" ||
		in.SessionKey == "" || in.UserID == "" || in.Source == "" || strings.TrimSpace(in.Body) == "" {
		return in, fmt.Errorf("%w: intervention id, root, task, session, user, source and body required", ErrDirectInterventionInvalid)
	}
	switch in.Kind {
	case DirectInterventionKindInstruction, DirectInterventionKindConsultation, DirectInterventionKindStop:
	default:
		return in, fmt.Errorf("%w: unknown kind %q", ErrDirectInterventionInvalid, in.Kind)
	}
	if in.At.IsZero() {
		in.At = time.Now().UTC()
	} else {
		in.At = in.At.UTC()
	}
	return in, nil
}

// Record 在一个事务里推进本地输入版本、登记干预并写入 Router 待通知引用。
// 同一 intervention_id 同内容重放返回原记录且不重复推进版本；异内容冲突。
