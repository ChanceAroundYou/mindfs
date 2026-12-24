package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type ProjectObserveStore struct {
	db          *sql.DB
	now         func() time.Time
	baseBackoff time.Duration
	maxBackoff  time.Duration
}

var (
	projectObserveMigrateMu sync.Mutex
	projectObserveMigrated  = map[*sql.DB]struct{}{}
)

const projectObserveSchema = `
CREATE TABLE IF NOT EXISTS project_observe_schedules (
  root_id TEXT NOT NULL,
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  next_at TEXT NOT NULL DEFAULT '',
  failures INTEGER NOT NULL DEFAULT 0,
  last_signal TEXT NOT NULL DEFAULT '',
  last_reason TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, source_kind, source_id)
);
CREATE TABLE IF NOT EXISTS project_observe_evidence (
  root_id TEXT NOT NULL,
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  change_version TEXT NOT NULL,
  signal TEXT NOT NULL,
  status TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  evidence_json TEXT NOT NULL DEFAULT '{}',
  observed_at TEXT NOT NULL,
  PRIMARY KEY (root_id, source_kind, source_id, change_version)
);
`

func NewProjectObserveStore(db *sql.DB) *ProjectObserveStore {
	return &ProjectObserveStore{db: db, now: time.Now, baseBackoff: 30 * time.Second, maxBackoff: 30 * time.Minute}
}

func (s *TaskStore) ProjectObserve() *ProjectObserveStore {
	o := NewProjectObserveStore(s.db)
	if s.now != nil {
		o.now = s.now
	}
	return o
}

func (o *ProjectObserveStore) SetBackoff(base, max time.Duration) {
	if o == nil {
		return
	}
	if base > 0 {
		o.baseBackoff = base
	}
	if max > 0 {
		o.maxBackoff = max
	}
}

func (o *ProjectObserveStore) ensure() error {
	if o == nil || o.db == nil {
		return errors.New("project observe: store not initialized")
	}
	projectObserveMigrateMu.Lock()
	_, done := projectObserveMigrated[o.db]
	projectObserveMigrateMu.Unlock()
	if done {
		return nil
	}
	if _, err := o.db.Exec(projectObserveSchema); err != nil {
		return fmt.Errorf("project observe: ensure schema: %w", err)
	}
	projectObserveMigrateMu.Lock()
	projectObserveMigrated[o.db] = struct{}{}
	projectObserveMigrateMu.Unlock()
	return nil
}

func (o *ProjectObserveStore) clockNow() time.Time {
	if o != nil && o.now != nil {
		return o.now().UTC()
	}
	return time.Now().UTC()
}

func projectObserveEvidenceVersion(ev ProjectObserveEvidence, class ProjectObserveClass) string {
	if v := strings.TrimSpace(ev.ChangeVersion); v != "" {
		return v
	}
	raw, _ := json.Marshal(struct {
		RunID, ObservedRunID, Detail, Checkpoint, OutputPath string
		OutputBytes                                          int64
		HeartbeatAt                                          time.Time
		PID                                                  int
		Signal                                               ProjectObserveSignal
	}{
		RunID: ev.RunID, ObservedRunID: ev.ObservedRunID, Detail: ev.Detail,
		Checkpoint: ev.Checkpoint, OutputPath: ev.OutputPath, OutputBytes: ev.OutputBytes,
		HeartbeatAt: ev.HeartbeatAt.UTC(), PID: ev.PID, Signal: class.Signal,
	})
	sum := sha256.Sum256(raw)
	return "obs:" + hex.EncodeToString(sum[:12])
}

func projectObserveWaitObservation(ev ProjectObserveEvidence, class ProjectObserveClass) ProjectWaitObservation {
	evidence, _ := json.Marshal(map[string]any{
		"signal": class.Signal, "authoritative": ev.Authoritative,
		"kind": ev.Kind, "run_id": ev.RunID, "observed_run_id": ev.ObservedRunID,
		"heartbeat_at": ev.HeartbeatAt, "heartbeat_ttl": ev.HeartbeatTTL.String(),
		"observer_connected": ev.ObserverConnected, "observer_error": ev.ObserverError,
		"checkpoint": ev.Checkpoint, "pid": ev.PID, "output_path": ev.OutputPath,
		"output_bytes": ev.OutputBytes, "detail": ev.Detail,
	})
	return ProjectWaitObservation{
		SourceKind:    ev.SourceKind,
		SourceID:      ev.SourceID,
		RunID:         ev.RunID,
		ChangeVersion: projectObserveEvidenceVersion(ev, class),
		Status:        class.Status,
		Reason:        class.Reason,
		EvidenceJSON:  string(evidence),
	}
}

func projectObserveFillDefaults(ev *ProjectObserveEvidence, req ProjectObserveRequest) {
	if ev.SourceKind == "" {
		ev.SourceKind = ProjectWaitSourceExternal
	}
	if strings.TrimSpace(ev.SourceID) == "" {
		ev.SourceID = strings.TrimSpace(req.SourceID)
	}
	if strings.TrimSpace(ev.RunID) == "" {
		ev.RunID = strings.TrimSpace(req.RunID)
	}
}

// ObserveLocalEvent 应用本地任务事件：不触达外部适配器、不退避、不调用模型。
func (o *ProjectObserveStore) ObserveLocalEvent(
	ctx context.Context,
	ws *WaitSet,
	waitID, conditionID string,
	ev ProjectObserveEvidence,
) (ProjectObserveResult, error) {
	if err := o.ensure(); err != nil {
		return ProjectObserveResult{}, err
	}
	if ws == nil {
		return ProjectObserveResult{}, fmt.Errorf("%w: wait set required", ErrProjectObserveInvalid)
	}
	projectObserveFillDefaults(&ev, ProjectObserveRequest{RunID: ev.RunID, SourceID: ev.SourceID})
	if strings.TrimSpace(ev.SourceID) == "" {
		return ProjectObserveResult{}, fmt.Errorf("%w: source id required", ErrProjectObserveInvalid)
	}
	class, err := ClassifyProjectObservation(ev, o.clockNow())
	if err != nil {
		return ProjectObserveResult{}, err
	}
	obs := projectObserveWaitObservation(ev, class)
	wait, applied, err := ws.ObserveSource(ctx, waitID, conditionID, obs)
	if err != nil {
		return ProjectObserveResult{Class: class}, err
	}
	if err := o.recordEvidence(ctx, wait.RootID, ev, class, obs); err != nil {
		return ProjectObserveResult{Wait: wait, Applied: applied, Class: class}, err
	}
	return ProjectObserveResult{Wait: wait, Applied: applied, Class: class}, nil
}

// ObserveExternal 在低频退避到期后调用授权只读适配器核实外部状态，把分类结果
// 送入持久等待；未到期时不触达适配器。
func (o *ProjectObserveStore) ObserveExternal(
	ctx context.Context,
	ws *WaitSet,
	waitID, conditionID string,
	req ProjectObserveRequest,
	adapter ProjectObserveAdapter,
) (ProjectObserveResult, error) {
	if err := o.ensure(); err != nil {
		return ProjectObserveResult{}, err
	}
	if ws == nil {
		return ProjectObserveResult{}, fmt.Errorf("%w: wait set required", ErrProjectObserveInvalid)
	}
	if adapter == nil || !adapter.AuthorizedReadOnly() {
		return ProjectObserveResult{}, ErrProjectObserveUnauthorized
	}
	req.RootID = strings.TrimSpace(req.RootID)
	req.SourceID = strings.TrimSpace(req.SourceID)
	if req.RootID == "" || req.SourceID == "" {
		return ProjectObserveResult{}, fmt.Errorf("%w: root id and source id required", ErrProjectObserveInvalid)
	}
	now := o.clockNow()
	nextAt, failures, err := o.loadSchedule(ctx, req.RootID, ProjectWaitSourceExternal, req.SourceID)
	if err != nil {
		return ProjectObserveResult{}, err
	}
	if !nextAt.IsZero() && now.Before(nextAt) {
		return ProjectObserveResult{Skipped: true}, nil
	}
	ev, readErr := adapter.ReadObservation(ctx, req)
	if readErr != nil {
		class := ProjectObserveClass{
			Signal: ProjectObserveSignalObserverFailure, Status: ProjectWaitObservationPending,
			Reason: "observer failure: " + readErr.Error(),
		}
		_ = o.scheduleNext(ctx, req.RootID, ProjectWaitSourceExternal, req.SourceID, now, failures+1, class)
		return ProjectObserveResult{Class: class}, readErr
	}
	projectObserveFillDefaults(&ev, req)
	class, err := ClassifyProjectObservation(ev, now)
	if err != nil {
		return ProjectObserveResult{}, err
	}
	obs := projectObserveWaitObservation(ev, class)
	wait, applied, applyErr := ws.ObserveSource(ctx, waitID, conditionID, obs)
	if applyErr != nil {
		return ProjectObserveResult{Class: class}, applyErr
	}
	if err := o.recordEvidence(ctx, req.RootID, ev, class, obs); err != nil {
		return ProjectObserveResult{Wait: wait, Applied: applied, Class: class}, err
	}
	nextFailures := failures
	switch class.Signal {
	case ProjectObserveSignalSucceeded, ProjectObserveSignalExplicitFailure,
		ProjectObserveSignalRunChanged, ProjectObserveSignalCheckpoint:
		nextFailures = 0
	default:
		nextFailures++
	}
	if err := o.scheduleNext(ctx, req.RootID, ProjectWaitSourceExternal, req.SourceID, now, nextFailures, class); err != nil {
		return ProjectObserveResult{Wait: wait, Applied: applied, Class: class}, err
	}
	return ProjectObserveResult{Wait: wait, Applied: applied, Class: class}, nil
}

func (o *ProjectObserveStore) recordEvidence(ctx context.Context, rootID string, ev ProjectObserveEvidence, class ProjectObserveClass, obs ProjectWaitObservation) error {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return nil
	}
	_, err := o.db.ExecContext(ctx, `
INSERT INTO project_observe_evidence
(root_id, source_kind, source_id, change_version, signal, status, reason, evidence_json, observed_at)
VALUES (?,?,?,?,?,?,?,?,?)
ON CONFLICT(root_id, source_kind, source_id, change_version) DO UPDATE SET
  signal=excluded.signal, status=excluded.status, reason=excluded.reason,
  evidence_json=excluded.evidence_json, observed_at=excluded.observed_at`,
		rootID, string(ev.SourceKind), obs.SourceID,
		obs.ChangeVersion, string(class.Signal), string(class.Status), class.Reason,
		obs.EvidenceJSON, formatProjectWaitTime(o.clockNow()))
	if err != nil {
		return fmt.Errorf("project observe: record evidence: %w", err)
	}
	return nil
}

func (o *ProjectObserveStore) loadSchedule(ctx context.Context, rootID string, kind ProjectWaitSourceKind, sourceID string) (time.Time, int, error) {
	var nextAt string
	var failures int
	err := o.db.QueryRowContext(ctx, `
SELECT next_at, failures FROM project_observe_schedules
WHERE root_id=? AND source_kind=? AND source_id=?`,
		rootID, string(kind), sourceID).Scan(&nextAt, &failures)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, 0, nil
	}
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("project observe: load schedule: %w", err)
	}
	return parseProjectWaitTime(nextAt), failures, nil
}

func (o *ProjectObserveStore) scheduleNext(ctx context.Context, rootID string, kind ProjectWaitSourceKind, sourceID string, now time.Time, failures int, class ProjectObserveClass) error {
	if failures < 0 {
		failures = 0
	}
	delay := o.baseBackoff
	if delay <= 0 {
		delay = 30 * time.Second
	}
	for i := 1; i < failures && delay < o.maxBackoff && o.maxBackoff > 0; i++ {
		delay *= 2
	}
	if o.maxBackoff > 0 && delay > o.maxBackoff {
		delay = o.maxBackoff
	}
	next := now.Add(delay)
	_, err := o.db.ExecContext(ctx, `
INSERT INTO project_observe_schedules
(root_id, source_kind, source_id, next_at, failures, last_signal, last_reason, updated_at)
VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(root_id, source_kind, source_id) DO UPDATE SET
  next_at=excluded.next_at, failures=excluded.failures,
  last_signal=excluded.last_signal, last_reason=excluded.last_reason,
  updated_at=excluded.updated_at`,
		rootID, string(kind), sourceID, formatProjectWaitTime(next), failures,
		string(class.Signal), class.Reason, formatProjectWaitTime(now))
	if err != nil {
		return fmt.Errorf("project observe: save schedule: %w", err)
	}
	return nil
}

func (o *ProjectObserveStore) NextCheck(ctx context.Context, rootID string, kind ProjectWaitSourceKind, sourceID string) (time.Time, error) {
	if err := o.ensure(); err != nil {
		return time.Time{}, err
	}
	next, _, err := o.loadSchedule(ctx, strings.TrimSpace(rootID), kind, strings.TrimSpace(sourceID))
	return next, err
}
