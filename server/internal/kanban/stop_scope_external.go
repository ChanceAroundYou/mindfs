package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// RegisterStopScopeExternalJob 登记外部计算/作业的资源事实。重复登记同一
// job_id 是幂等读取：已进入停止/未确认的作业不会被登记动作重新启动。
func (s *Service) RegisterStopScopeExternalJob(ctx context.Context, job StopScopeExternalJobRecord) error {
	if s == nil {
		return errors.New("stop scope service required")
	}
	job.JobID = strings.TrimSpace(job.JobID)
	job.RootID = strings.TrimSpace(job.RootID)
	job.TaskID = strings.TrimSpace(job.TaskID)
	if job.JobID == "" || job.RootID == "" || job.TaskID == "" {
		return fmt.Errorf("%w: external job requires job_id, root_id and task_id", ErrStopScopeInvalid)
	}
	store, err := s.taskStore(job.RootID)
	if err != nil {
		return err
	}
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return err
	}
	existing, err := loadStopScopeExternalJob(ctx, store.db, job.JobID)
	if err == nil {
		job = existing
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := time.Now().UTC()
	job.RootID, job.TaskID = strings.TrimSpace(job.RootID), strings.TrimSpace(job.TaskID)
	job.RunID = strings.TrimSpace(job.RunID)
	job.RunflowNodeID = strings.TrimSpace(job.RunflowNodeID)
	job.WorkerDelegationID = strings.TrimSpace(job.WorkerDelegationID)
	job.Resource = strings.TrimSpace(job.Resource)
	job.State = strings.TrimSpace(job.State)
	if job.State == "" {
		job.State = "running"
	}
	if job.State == "running" {
		job.ResourceHeld = true
		job.Confirmed = false
	}
	job.CreatedAt = now
	job.UpdatedAt = now
	if _, err := store.db.ExecContext(ctx, `INSERT INTO stop_scope_external_jobs(
job_id,root_id,task_id,run_id,runflow_node_id,worker_delegation_id,resource,state,fact,
request_id,stop_scope_id,stop_reason,resource_held,confirmed,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		job.JobID, job.RootID, job.TaskID, job.RunID, job.RunflowNodeID,
		job.WorkerDelegationID, job.Resource, job.State, job.Fact, job.RequestID,
		job.StopScopeID, job.StopReason, boolInt(job.ResourceHeld), boolInt(job.Confirmed),
		formatProjectTime(job.CreatedAt), formatProjectTime(job.UpdatedAt)); err != nil {
		return fmt.Errorf("stop scope: register external job: %w", err)
	}
	return nil
}

const stopScopeExternalColumns = `job_id,root_id,task_id,run_id,runflow_node_id,
worker_delegation_id,resource,state,fact,request_id,stop_scope_id,stop_reason,
resource_held,confirmed,created_at,updated_at`

func scanStopScopeExternalJob(row interface{ Scan(...any) error }) (StopScopeExternalJobRecord, error) {
	var job StopScopeExternalJobRecord
	var held, confirmed int
	var created, updated string
	err := row.Scan(&job.JobID, &job.RootID, &job.TaskID, &job.RunID, &job.RunflowNodeID,
		&job.WorkerDelegationID, &job.Resource, &job.State, &job.Fact, &job.RequestID,
		&job.StopScopeID, &job.StopReason, &held, &confirmed, &created, &updated)
	if err != nil {
		return StopScopeExternalJobRecord{}, err
	}
	job.ResourceHeld = held != 0
	job.Confirmed = confirmed != 0
	job.CreatedAt = parseProjectTime(created)
	job.UpdatedAt = parseProjectTime(updated)
	return job, nil
}

func loadStopScopeExternalJob(ctx context.Context, db *sql.DB, jobID string) (StopScopeExternalJobRecord, error) {
	row := db.QueryRowContext(ctx, `SELECT `+stopScopeExternalColumns+` FROM stop_scope_external_jobs WHERE job_id=?`, strings.TrimSpace(jobID))
	return scanStopScopeExternalJob(row)
}

func saveStopScopeExternalJob(ctx context.Context, db *sql.DB, job StopScopeExternalJobRecord) error {
	job.UpdatedAt = time.Now().UTC()
	_, err := db.ExecContext(ctx, `UPDATE stop_scope_external_jobs SET
state=?, fact=?, request_id=?, stop_scope_id=?, stop_reason=?, resource_held=?, confirmed=?, updated_at=?
WHERE job_id=?`,
		job.State, job.Fact, job.RequestID, job.StopScopeID, job.StopReason,
		boolInt(job.ResourceHeld), boolInt(job.Confirmed), formatProjectTime(job.UpdatedAt), job.JobID)
	if err != nil {
		return fmt.Errorf("stop scope: update external job %s: %w", job.JobID, err)
	}
	return nil
}

// ListStopScopeExternalJobs 按 root + task 列出外部作业事实。
func (s *Service) ListStopScopeExternalJobs(ctx context.Context, rootID, taskID string) ([]StopScopeExternalJobRecord, error) {
	if s == nil {
		return nil, errors.New("stop scope service required")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	if err := ensureStopScopeSchema(ctx, store.db); err != nil {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT `+stopScopeExternalColumns+` FROM stop_scope_external_jobs WHERE task_id=? ORDER BY created_at, job_id`, strings.TrimSpace(taskID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StopScopeExternalJobRecord
	for rows.Next() {
		job, err := scanStopScopeExternalJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func externalJobsForTask(ctx context.Context, store *TaskStore, taskID string) ([]StopScopeExternalJobRecord, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT `+stopScopeExternalColumns+` FROM stop_scope_external_jobs WHERE task_id=? ORDER BY created_at, job_id`, strings.TrimSpace(taskID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StopScopeExternalJobRecord
	for rows.Next() {
		job, err := scanStopScopeExternalJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func addUnconfirmedResource(res *StopScopeResult, resource string) {
	resource = strings.TrimSpace(resource)
	if resource == "" {
		return
	}
	for _, existing := range res.UnconfirmedResources {
		if existing == resource {
			return
		}
	}
	res.UnconfirmedResources = append(res.UnconfirmedResources, resource)
}

func stopExternalJob(ctx context.Context, store *TaskStore, job StopScopeExternalJobRecord, req StopScopeRequest, res *StopScopeResult) error {
	resourceName := job.Resource
	if resourceName == "" {
		resourceName = "external_job:" + job.JobID
	}
	switch job.State {
	case "stopped":
		res.Facts = append(res.Facts, fmt.Sprintf("external job %s already stopped", job.JobID))
		return nil
	case "stopping", "unconfirmed":
		// 已经发出过停止请求但尚未确认：保留资源占用与事实，绝不重启或重复派发。
		if job.Fact != "" {
			res.Facts = append(res.Facts, job.Fact)
		}
		addUnconfirmedResource(res, resourceName)
		return nil
	}
	// 先持久化 stopping 意图，再调用控制器：进程若在此处退出，事实仍是
	// 「停止未确认」，而不是「作业不存在」或可被当作已停止。
	job.State = "stopping"
	job.StopScopeID = req.ScopeID
	job.StopReason = req.Reason
	job.RequestID = req.ScopeID
	job.ResourceHeld = true
	job.Confirmed = false
	job.Fact = "external stop requested"
	if err := saveStopScopeExternalJob(ctx, store.db, job); err != nil {
		return err
	}
	controller := stopScopePorts.external(store.db)
	if controller == nil {
		job.State = "unconfirmed"
		job.Fact = "external stop unconfirmed: controller unavailable"
		job.ResourceHeld = true
		job.Confirmed = false
		if err := saveStopScopeExternalJob(ctx, store.db, job); err != nil {
			return err
		}
		res.Facts = append(res.Facts, job.Fact)
		addUnconfirmedResource(res, resourceName)
		return nil
	}
	confirmed, fact, err := controller.StopExternalJob(ctx, StopScopeExternalStop{
		ScopeID: req.ScopeID, RootID: job.RootID, TaskID: job.TaskID,
		RunID: job.RunID, RunflowNodeID: job.RunflowNodeID, JobID: job.JobID,
		WorkerDelegationID: job.WorkerDelegationID, Resource: job.Resource,
		Reason: req.Reason, Actor: req.Actor,
	})
	fact = strings.TrimSpace(fact)
	if err != nil && fact == "" {
		fact = "external stop error: " + err.Error()
	}
	if err != nil || !confirmed {
		if fact == "" {
			fact = "external stop unconfirmed"
		}
		job.State = "unconfirmed"
		job.Fact = fact
		job.ResourceHeld = true
		job.Confirmed = false
		if err := saveStopScopeExternalJob(ctx, store.db, job); err != nil {
			return err
		}
		res.Facts = append(res.Facts, fact)
		addUnconfirmedResource(res, resourceName)
		return nil
	}
	if fact == "" {
		fact = "external job stopped"
	}
	job.State = "stopped"
	job.Fact = fact
	job.ResourceHeld = false
	job.Confirmed = true
	if err := saveStopScopeExternalJob(ctx, store.db, job); err != nil {
		return err
	}
	res.Facts = append(res.Facts, fact)
	return nil
}

func (s *Service) stopExternalJobsForTask(ctx context.Context, store *TaskStore, req StopScopeRequest, res *StopScopeResult, nodeRunID, nodeID string) error {
	jobs, err := externalJobsForTask(ctx, store, req.TaskID)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if nodeRunID != "" || nodeID != "" {
			if job.RunflowNodeID != nodeRunID && job.RunflowNodeID != nodeID {
				continue
			}
		}
		if err := stopExternalJob(ctx, store, job, req, res); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) applyExternalJobScope(ctx context.Context, store *TaskStore, task Task, req StopScopeRequest, res *StopScopeResult) error {
	job, err := loadStopScopeExternalJob(ctx, store.db, req.ExternalJobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: external job %s not found", ErrStopScopeNotFound, req.ExternalJobID)
		}
		return err
	}
	if job.RootID != task.RootID || job.TaskID != task.ID {
		return fmt.Errorf("%w: external job %s does not belong to task %s", ErrStopScopeInvalid, job.JobID, task.ID)
	}
	res.Scope.RunID = job.RunID
	res.Scope.RunflowNodeID = job.RunflowNodeID
	res.Scope.SessionKey = req.SessionKey
	if err := stopExternalJob(ctx, store, job, req, res); err != nil {
		return err
	}
	return nil
}
