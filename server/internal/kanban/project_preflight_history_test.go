package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 第十三批（G-WTQ）：本机单任务试点的只读预检。它复用
// ProjectCutover.ResolveTask / ResolveMain 与 ProjectDialogActionPilotStatus
// 把当前归属、代次、冻结、未决认领、主对话同代绑定与显式试点资格汇成结构化
// 事实，供试点前人工核对。预检不开启试点、不写切换/授权/动作账本；ResolveTask
// 只查归属、ResolveMain 只定位同代主对话，二者与本预检都不授予权限。
// 试点合格（工具可见）不等于动作获授权：动作执行仍须 ProjectActionSubmitter
// 对 project_authorized_actions 的真实授权核对
// （requireProjectDialogActionAuthorization），本预检不预造任何授权记录。

// 绑定状态把「从未绑定」与「丢绑定」分开报告：前者没有任何项目上下文与切换
// 记录，后者切换/认领记录仍在但当前权威绑定已失配，处置路径完全不同。
const (
	ProjectPilotBindingNone  = "none"
	ProjectPilotBindingBound = "bound"
	ProjectPilotBindingLost  = "lost"
)

// ProjectPilotPreflight 是一次只读预检的全部结构化事实。
type ProjectPilotPreflight struct {
	RootID string
	TaskID string
	// BindingState 取值 none / bound / lost。
	BindingState string
	// Owner 是当前调度归属方；OwnerRecorded 表示已有切换记录（否则默认旧方）。
	Owner            ProjectCutoverSide
	OwnerRecorded    bool
	Phase            ProjectCutoverPhase
	Frozen           bool
	Generation       int64
	UnresolvedClaims int
	// MainSameGeneration 表示按当前任务绑定解析到了同代次的权威项目主对话；
	// 解析失败时 MainReason 给出可查原因。
	MainSameGeneration bool
	MainReason         string
	// ExplicitPilot 表示服务端是否配置了显式试点；Pilot 是该主对话下的
	// 只读资格判定，Reason 为空即当前可查且合格。
	PilotRevision      int64 `json:"-"`
	ExplicitPilot      bool
	PilotOccupyingTask string
	PilotExpired       bool
	PilotExpiresAt     time.Time
	PilotRenewable     bool
	Pilot              ProjectDialogActionPilotStatus
	// ActionAuthorizationRequired 恒为 true：工具可见不证明动作获授权，
	// 任何动作仍须独立授权核对，本预检不因此发放许可。
	ActionAuthorizationRequired bool
	// Reason 汇总预检层面的不可用原因（未绑定、丢绑定等），可查。
	Reason string
}

// ProjectPilotPreflight 只读评估单个任务在本机单任务试点下的事实。任务不存在
// 或目标失配返回错误；丢绑定作为事实报告而不抹平。
func (s *Service) ProjectPilotPreflight(ctx context.Context, rootID, taskID string) (ProjectPilotPreflight, error) {
	if s == nil {
		return ProjectPilotPreflight{}, errors.New("project pilot preflight: service unavailable")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectPilotPreflight{}, fmt.Errorf("project pilot preflight: task store: %w", err)
	}
	out := ProjectPilotPreflight{
		RootID: strings.TrimSpace(rootID), TaskID: strings.TrimSpace(taskID),
		Owner: ProjectCutoverSideLegacy, Phase: ProjectCutoverPhaseActive,
		ActionAuthorizationRequired: true,
	}
	pilot := s.taskPilot(out.RootID, out.TaskID)
	if pilot != nil {
		out.PilotRevision = pilot.revision()
	}
	out.ExplicitPilot = pilot != nil && pilot.TaskID == out.TaskID && pilot.RootID == out.RootID

	if out.ExplicitPilot {
		out.PilotExpiresAt = pilot.ExpiresAt
		out.PilotExpired = !pilot.ExpiresAt.IsZero() && !time.Now().UTC().Before(pilot.ExpiresAt)
	}
	out.Pilot.Reason = "project task binding unavailable"
	state, err := store.ProjectCutover().ResolveTask(ctx, out.RootID, out.TaskID)
	if errors.Is(err, ErrProjectCutoverBindingMismatch) {
		out.BindingState = ProjectPilotBindingLost
		out.Reason = err.Error()
		out.Owner, out.Phase = "", ""
		out.Pilot.Reason = out.Reason
		return out, nil
	}
	if err != nil {
		return ProjectPilotPreflight{}, err
	}
	out.Owner, out.OwnerRecorded = state.Owner, state.Recorded
	out.Phase = state.Phase
	out.Frozen = state.Phase == ProjectCutoverPhaseFrozen
	out.Generation = state.Generation
	out.UnresolvedClaims = state.UnresolvedClaims
	if strings.TrimSpace(state.Binding.TaskID) == "" {
		out.BindingState = ProjectPilotBindingNone
		out.Reason = "task has no project binding"
		if out.ExplicitPilot {
			out.Pilot.Reason = out.Reason
		}
		return out, nil
	}
	out.BindingState = ProjectPilotBindingBound

	var main ProjectContext
	if resolved, merr := store.ProjectCutover().ResolveMain(ctx, state.Binding); merr != nil {
		out.MainReason = merr.Error()
	} else {
		main = resolved
		out.MainSameGeneration = resolved.Ref == state.Binding.Ref &&
			resolved.ProjectID == state.Binding.ProjectID && resolved.OwnerID == state.Binding.OwnerID
	}
	if out.ExplicitPilot && out.PilotExpired && !s.legacyProjectOwnerAccess(ctx, main, pilot) && out.MainSameGeneration && pilot.ActorID == s.ApprovalUser() && state.Recorded && state.Owner == ProjectCutoverSideProject && state.Phase == ProjectCutoverPhaseActive && state.Generation == pilot.CutoverGeneration && state.Binding.ProjectID == pilot.ProjectID && state.Binding.Ref.RootInstance == pilot.RootInstance && state.Binding.Ref.Revision == pilot.BindingRevision {
		out.PilotRenewable = true
	}
	if out.ExplicitPilot {
		status := s.taskPilotStatus(ctx, main, out.TaskID)
		if s.taskPilot(out.RootID, out.TaskID) != pilot || status.TaskID != out.TaskID {
			out.ExplicitPilot = false
			out.Pilot.Reason = "pilot changed during preflight"
		} else {
			out.Pilot = status
			if status.Eligible && s.legacyProjectOwnerAccess(ctx, main, pilot) {
				out.PilotRevision = s.projectOwnerRevision(ctx, main, pilot)
				out.PilotExpiresAt = time.Time{}
				out.PilotExpired = false
			}
		}
	}
	return out, nil
}
