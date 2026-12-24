package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 4b 观察与核实（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 本地任务变化走事件（ObserveLocalEvent），没有模型调用；外部状态只能通过
// 显式声明只读授权的 ProjectObserveAdapter 核实，并按持久化计划低频退避。
// 观察证据必须区分心跳过期、观察器失联/故障、检查点、Run 变化和明确失败；
// 只有权威事件或授权只读适配器给出的明确成功才能结算等待。PID 还活着、输出
// 文件非空/为空或观察器失联都不能判成功。

type ProjectObserveKind string

const (
	ProjectObserveHeartbeat       ProjectObserveKind = "heartbeat"
	ProjectObserveCheckpoint      ProjectObserveKind = "checkpoint"
	ProjectObserveExplicitSuccess ProjectObserveKind = "explicit_success"
	ProjectObserveExplicitFailure ProjectObserveKind = "explicit_failure"
)

type ProjectObserveSignal string

const (
	ProjectObserveSignalPending              ProjectObserveSignal = "pending"
	ProjectObserveSignalHeartbeatExpired     ProjectObserveSignal = "heartbeat_expired"
	ProjectObserveSignalObserverDisconnected ProjectObserveSignal = "observer_disconnected"
	ProjectObserveSignalObserverFailure      ProjectObserveSignal = "observer_failure"
	ProjectObserveSignalCheckpoint           ProjectObserveSignal = "checkpoint"
	ProjectObserveSignalRunChanged           ProjectObserveSignal = "run_changed"
	ProjectObserveSignalExplicitFailure      ProjectObserveSignal = "explicit_failure"
	ProjectObserveSignalSucceeded            ProjectObserveSignal = "succeeded"
)

// ProjectObserveEvidence 是一次本地事件或只读核实的输入。Authoritative 只有
// 在来源本身是权威事件/授权只读适配器的明确结论时才可为 true；PID、文件大小
// 只是旁证，不能单独证明成功。
type ProjectObserveEvidence struct {
	SourceKind        ProjectWaitSourceKind `json:"source_kind"`
	SourceID          string                `json:"source_id"`
	RunID             string                `json:"run_id"`
	ObservedRunID     string                `json:"observed_run_id,omitempty"`
	ChangeVersion     string                `json:"change_version,omitempty"`
	Kind              ProjectObserveKind    `json:"kind,omitempty"`
	Authoritative     bool                  `json:"authoritative,omitempty"`
	HeartbeatAt       time.Time             `json:"heartbeat_at,omitempty"`
	HeartbeatTTL      time.Duration         `json:"heartbeat_ttl,omitempty"`
	ObserverConnected *bool                 `json:"observer_connected,omitempty"`
	ObserverError     string                `json:"observer_error,omitempty"`
	Checkpoint        string                `json:"checkpoint,omitempty"`
	PID               int                   `json:"pid,omitempty"`
	OutputPath        string                `json:"output_path,omitempty"`
	OutputBytes       int64                 `json:"output_bytes,omitempty"`
	Detail            string                `json:"detail,omitempty"`
}

type ProjectObserveClass struct {
	Signal ProjectObserveSignal         `json:"signal"`
	Status ProjectWaitObservationStatus `json:"status"`
	Reason string                       `json:"reason"`
}

var (
	ErrProjectObserveUnauthorized = errors.New("project observe: adapter is not authorized read-only")
	ErrProjectObserveInvalid      = errors.New("project observe: invalid evidence")
)

// ClassifyProjectObservation 把一次观察归入明确类别；顺序保证旧 Run 的迟到
// 成功不会覆盖 Run 变化，失联/心跳过期不会判成功，空文件与 PID 永远只是 pending。
func ClassifyProjectObservation(ev ProjectObserveEvidence, now time.Time) (ProjectObserveClass, error) {
	ev.RunID = strings.TrimSpace(ev.RunID)
	ev.ObservedRunID = strings.TrimSpace(ev.ObservedRunID)
	ev.ObserverError = strings.TrimSpace(ev.ObserverError)
	ev.Detail = strings.TrimSpace(ev.Detail)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if ev.RunID != "" && ev.ObservedRunID != "" && ev.ObservedRunID != ev.RunID {
		return ProjectObserveClass{
			Signal: ProjectObserveSignalRunChanged, Status: ProjectWaitObservationException,
			Reason: fmt.Sprintf("run changed: expected %s, observed %s", ev.RunID, ev.ObservedRunID),
		}, nil
	}
	if ev.ObserverConnected != nil && !*ev.ObserverConnected {
		return ProjectObserveClass{
			Signal: ProjectObserveSignalObserverDisconnected, Status: ProjectWaitObservationPending,
			Reason: "observer disconnected; outcome is unknown, not success",
		}, nil
	}
	if ev.ObserverError != "" {
		return ProjectObserveClass{
			Signal: ProjectObserveSignalObserverFailure, Status: ProjectWaitObservationPending,
			Reason: "observer failure: " + ev.ObserverError,
		}, nil
	}
	if ev.HeartbeatTTL > 0 && (ev.HeartbeatAt.IsZero() || now.Sub(ev.HeartbeatAt) > ev.HeartbeatTTL) {
		return ProjectObserveClass{
			Signal: ProjectObserveSignalHeartbeatExpired, Status: ProjectWaitObservationPending,
			Reason: "heartbeat expired; liveness is not success",
		}, nil
	}
	switch ev.Kind {
	case ProjectObserveExplicitFailure:
		if !ev.Authoritative {
			return ProjectObserveClass{
				Signal: ProjectObserveSignalPending, Status: ProjectWaitObservationPending,
				Reason: "unverified failure signal ignored until confirmed",
			}, nil
		}
		reason := ev.Detail
		if reason == "" {
			reason = "explicit failure reported"
		}
		return ProjectObserveClass{
			Signal: ProjectObserveSignalExplicitFailure, Status: ProjectWaitObservationException,
			Reason: reason,
		}, nil
	case ProjectObserveExplicitSuccess:
		if !ev.Authoritative {
			return ProjectObserveClass{
				Signal: ProjectObserveSignalPending, Status: ProjectWaitObservationPending,
				Reason: "success requires authoritative event or authorized read-only verification",
			}, nil
		}
		reason := ev.Detail
		if reason == "" {
			reason = "explicit success confirmed"
		}
		return ProjectObserveClass{
			Signal: ProjectObserveSignalSucceeded, Status: ProjectWaitObservationSatisfied,
			Reason: reason,
		}, nil
	case ProjectObserveCheckpoint:
		return checkpointClass(ev), nil
	}
	if strings.TrimSpace(ev.Checkpoint) != "" {
		return checkpointClass(ev), nil
	}
	if strings.TrimSpace(ev.OutputPath) != "" && ev.OutputBytes <= 0 {
		return ProjectObserveClass{
			Signal: ProjectObserveSignalPending, Status: ProjectWaitObservationPending,
			Reason: "empty output file is not success proof",
		}, nil
	}
	if ev.PID > 0 {
		return ProjectObserveClass{
			Signal: ProjectObserveSignalPending, Status: ProjectWaitObservationPending,
			Reason: fmt.Sprintf("process pid %d alone is not success proof", ev.PID),
		}, nil
	}
	reason := ev.Detail
	if reason == "" {
		reason = "observation pending"
	}
	return ProjectObserveClass{
		Signal: ProjectObserveSignalPending, Status: ProjectWaitObservationPending,
		Reason: reason,
	}, nil
}

func checkpointClass(ev ProjectObserveEvidence) ProjectObserveClass {
	point := strings.TrimSpace(ev.Checkpoint)
	if point == "" {
		point = "progress"
	}
	return ProjectObserveClass{
		Signal: ProjectObserveSignalCheckpoint, Status: ProjectWaitObservationPending,
		Reason: "checkpoint recorded: " + point,
	}
}

type ProjectObserveRequest struct {
	RootID     string `json:"root_id"`
	ProjectID  string `json:"project_id,omitempty"`
	SessionKey string `json:"session_key,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	SourceID   string `json:"source_id"`
}

// ProjectObserveAdapter 是外部状态的授权只读核实入口。实现方必须证明当前
// 请求只有读权限；Authorization 由注册方持有，适配器不接受本地写动作。
type ProjectObserveAdapter interface {
	AuthorizedReadOnly() bool
	ReadObservation(ctx context.Context, req ProjectObserveRequest) (ProjectObserveEvidence, error)
}

type ProjectObserveResult struct {
	Wait    ProjectWait         `json:"wait"`
	Applied bool                `json:"applied"`
	Skipped bool                `json:"skipped"`
	Class   ProjectObserveClass `json:"class"`
}
