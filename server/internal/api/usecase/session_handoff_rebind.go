package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mindfs/server/internal/session"
)

type HandoffBackgroundProcess struct {
	PID     int
	Name    string
	Private bool
}

type HandoffWriter struct {
	ID          string
	Description string
	SessionKey  string
	Generation  int64
}

// HandoffEnvironmentReport 是换绑前对工作区与旧写者的取证结果。
type HandoffEnvironmentReport struct {
	UncommittedChanges         []string
	PrivateBackgroundProcesses []HandoffBackgroundProcess
	ActiveWriters              []HandoffWriter
}

type HandoffStopReport struct {
	ConfirmedStopped bool
	RemainingWriters []HandoffWriter
	Detail           string
}

// HandoffEnvironment 是工作区/旧写者检查与停写确认的窄接口；无法确认时换绑必须阻止。
type HandoffEnvironment interface {
	Inspect(ctx context.Context, req HandoffRebindRequest) (HandoffEnvironmentReport, error)
	StopOldWriters(ctx context.Context, req HandoffRebindRequest) (HandoffStopReport, error)
}

type HandoffNativeRestoreRequest struct {
	RootID         string
	SessionKey     string
	Agent          string
	AgentSessionID string
	Generation     int64
}

type HandoffNativeRestoreResult struct {
	Reachable bool
	Detail    string
}

type HandoffNativeRebuildRequest struct {
	RootID     string
	SessionKey string
	Agent      string
	Generation int64
	Reason     string
}

type HandoffHarnessSwitchRequest struct {
	RootID     string
	SessionKey string
	FromAgent  string
	ToAgent    string
	Authority  HandoffAuthority
	Role       HandoffRole
	Generation int64
}

type HandoffDeliveryRequest struct {
	RootID           string
	SessionKey       string
	Agent            string
	Role             HandoffRole
	Generation       int64
	Trigger          HandoffTrigger
	Prompt           string
	Packet           HandoffPacket
	RebuiltThread    bool
	OldBindingFenced bool
}

type HandoffDeliveryReceipt struct {
	Delivered      bool
	AgentSessionID string
	Detail         string
}

// HandoffRuntime 是换绑交付的窄接口：恢复/重建原生线程、显式切换 Harness 与投递交接包。
// 原生恢复失败只重建同一 Harness 线程，不得由此改换 Harness。
type HandoffRuntime interface {
	RestoreNativeThread(ctx context.Context, req HandoffNativeRestoreRequest) (HandoffNativeRestoreResult, error)
	RebuildNativeThread(ctx context.Context, req HandoffNativeRebuildRequest) error
	SwitchHarness(ctx context.Context, req HandoffHarnessSwitchRequest) error
	DeliverPrompt(ctx context.Context, req HandoffDeliveryRequest) (HandoffDeliveryReceipt, error)
}

type HandoffRebindRequest struct {
	RootID         string
	ProjectID      string
	SessionKey     string
	TaskID         string
	OwnerRef       string
	Role           HandoffRole
	FromAgent      string
	ToAgent        string
	Authority      HandoffAuthority
	QuotaExhausted bool
	Message        string
	Manager        *session.Manager
	Environment    HandoffEnvironment
	Runtime        HandoffRuntime
	Now            time.Time
}

type HandoffRebindStatus string

const (
	HandoffRebindDelivered HandoffRebindStatus = "delivered"
	HandoffRebindBlocked   HandoffRebindStatus = "blocked"
)

type HandoffRebindResult struct {
	Status               HandoffRebindStatus
	BlockedReason        HandoffBlockedReason
	Notice               string
	RootID               string
	SessionKey           string
	Agent                string
	OldGeneration        int64
	NewGeneration        int64
	Fenced               bool
	Delivered            bool
	RebuiltThread        bool
	OldThreadUnreachable bool
	Packet               HandoffPacket
	Environment          HandoffEnvironmentReport
	MissingEvidence      []HandoffMissingEvidence
}

// RebindHandoff 执行安全换绑：先挡旧绑定 → 查未提交改动/后台进程/旧写者 →
// 确认停写 → 推进代次 → 恢复或同 Harness 重建原生线程 → 投递一次完整交接。
func (s *Service) RebindHandoff(ctx context.Context, req HandoffRebindRequest) (HandoffRebindResult, error) {
	rootID := strings.TrimSpace(req.RootID)
	sessionKey := strings.TrimSpace(req.SessionKey)
	if rootID == "" || sessionKey == "" {
		return HandoffRebindResult{}, errors.New("root id and session key required")
	}
	if req.Manager == nil {
		return HandoffRebindResult{}, errors.New("session manager required")
	}
	if rootID != req.Manager.Root().ID {
		return HandoffRebindResult{}, errors.New("handoff root does not match session manager")
	}
	if req.Environment == nil {
		return HandoffRebindResult{}, errors.New("handoff environment checker required")
	}
	if req.Runtime == nil {
		return HandoffRebindResult{}, errHandoffNilRuntime
	}
	authority := req.Authority
	if authority == "" {
		authority = HandoffAuthorityAuto
	}
	fromAgent := strings.TrimSpace(req.FromAgent)
	toAgent := strings.TrimSpace(req.ToAgent)
	if toAgent == "" {
		toAgent = fromAgent
	}
	if toAgent == "" {
		return HandoffRebindResult{}, errors.New("target agent required")
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	loaded, err := req.Manager.Get(ctx, sessionKey, 0)
	if err != nil {
		return HandoffRebindResult{}, fmt.Errorf("load session: %w", err)
	}
	role := handoffRoleForSession(loaded)
	if req.Role != "" && req.Role != role {
		return HandoffRebindResult{}, errors.New("handoff role does not match session")
	}
	if task := strings.TrimSpace(req.TaskID); task != "" && task != strings.TrimSpace(loaded.TaskID) {
		return HandoffRebindResult{}, errors.New("handoff task does not match session")
	}
	scope := HandoffScope{
		RootID: rootID, ProjectID: strings.TrimSpace(req.ProjectID),
		SessionKey: sessionKey, TaskID: strings.TrimSpace(req.TaskID),
		OwnerRef: strings.TrimSpace(req.OwnerRef),
	}
	if scope.TaskID == "" {
		scope.TaskID = strings.TrimSpace(loaded.TaskID)
	}
	if scope.OwnerRef == "" {
		scope.OwnerRef = handoffDefaultOwnerRef(role, loaded)
	}
	res := HandoffRebindResult{
		RootID: rootID, SessionKey: sessionKey, Agent: toAgent,
		OldGeneration: HandoffBindingGeneration(rootID, sessionKey),
	}
	res.NewGeneration = res.OldGeneration

	// 额度耗尽时不能由自动流程换 Harness、降级或付费，保留现场与等待。
	if req.QuotaExhausted && authority == HandoffAuthorityAuto {
		res.Status = HandoffRebindBlocked
		res.BlockedReason = HandoffBlockedQuotaExhausted
		res.Notice = handoffQuotaNotice
		res.Fenced = HandoffBindingFenced(rootID, sessionKey)
		return res, nil
	}
	// MindFS 不自动改换 Harness：跨 Harness 必须由用户（Router）或 Router（Worker）明确决定。
	// 不允许以空来源绕过切换检查。普通会话和 Router 由用户切换，Worker 由 Router 切换。
	switchAuthority := HandoffAuthorityUser
	if role == HandoffRoleWorker {
		switchAuthority = HandoffAuthorityRouter
	}
	if fromAgent == "" || (fromAgent != toAgent && authority != switchAuthority) {
		res.Status = HandoffRebindBlocked
		res.BlockedReason = HandoffBlockedHarnessSwitchUnauthorized
		res.Notice = "harness switch requires an explicit user or router decision"
		res.Fenced = HandoffBindingFenced(rootID, sessionKey)
		return res, nil
	}

	req.RootID = rootID
	req.SessionKey = sessionKey
	req.Role = role
	req.OwnerRef = scope.OwnerRef
	req.FromAgent = fromAgent
	req.ToAgent = toAgent
	req.Authority = authority

	// 1) 先挡旧绑定，旧代次的动作在换绑期间立即被拒绝。
	oldGen := HandoffFenceBinding(rootID, sessionKey)
	res.OldGeneration = oldGen
	res.NewGeneration = oldGen
	res.Fenced = true
	fenceSeq := handoffMaxExchangeSeq(loaded.Exchanges)

	// 2) 查未提交改动、私有后台进程与旧写者；检查失败或停写无法确认都不推进代次。
	report, err := req.Environment.Inspect(ctx, req)
	if err != nil {
		res.Status = HandoffRebindBlocked
		res.BlockedReason = HandoffBlockedInspectFailed
		res.Notice = "cannot confirm old writers and workspace state: " + err.Error()
		return res, nil
	}
	res.Environment = report
	stop, err := req.Environment.StopOldWriters(ctx, req)
	if err != nil {
		res.Status = HandoffRebindBlocked
		res.BlockedReason = HandoffBlockedStopError
		res.Notice = "failed to stop old writers: " + err.Error()
		return res, nil
	}
	if !stop.ConfirmedStopped || len(stop.RemainingWriters) != 0 {
		res.Status = HandoffRebindBlocked
		res.BlockedReason = HandoffBlockedWritersUnconfirmed
		detail := strings.TrimSpace(stop.Detail)
		if detail == "" {
			detail = "old writers could not be confirmed stopped"
		}
		res.Notice = detail
		return res, nil
	}

	// 3) 停写已确认：推进代次，之后才允许新绑定投递。
	newGen, err := HandoffAdvanceBinding(rootID, sessionKey)
	if err != nil {
		return res, err
	}
	res.NewGeneration = newGen

	if fromAgent != "" && fromAgent != toAgent {
		if err := req.Runtime.SwitchHarness(ctx, HandoffHarnessSwitchRequest{
			RootID: rootID, SessionKey: sessionKey, FromAgent: fromAgent, ToAgent: toAgent,
			Authority: authority, Role: role, Generation: newGen,
		}); err != nil {
			return res, fmt.Errorf("switch harness: %w", err)
		}
	}

	// 4) 恢复目标 Harness 的原生线程；失败则记缺失证据并在同一 Harness 重建线程。
	binding, err := req.Manager.FindAgentBinding(ctx, sessionKey, toAgent)
	if err != nil {
		return res, fmt.Errorf("find agent binding: %w", err)
	}
	oldThreadID := ""
	cursor := 0
	if binding != nil {
		oldThreadID = strings.TrimSpace(binding.AgentSessionID)
		cursor = binding.AgentCtxSeq
	}
	rebuilt := false
	oldUnreachable := false
	var extraMissing []HandoffMissingEvidence
	if oldThreadID != "" {
		restored, restoreErr := req.Runtime.RestoreNativeThread(ctx, HandoffNativeRestoreRequest{
			RootID: rootID, SessionKey: sessionKey, Agent: toAgent,
			AgentSessionID: oldThreadID, Generation: newGen,
		})
		if restoreErr != nil || !restored.Reachable {
			oldUnreachable = true
			rebuilt = true
			detail := strings.TrimSpace(restored.Detail)
			if restoreErr != nil {
				detail = restoreErr.Error()
			}
			if detail == "" {
				detail = "native thread unreachable"
			}
			extraMissing = append(extraMissing, HandoffMissingEvidence{Kind: "old_thread_unreachable", Detail: detail})
			if clearErr := req.Manager.ClearAgentSessionID(ctx, sessionKey, toAgent); clearErr != nil {
				return res, fmt.Errorf("clear stale agent session: %w", clearErr)
			}
			if rebuildErr := req.Runtime.RebuildNativeThread(ctx, HandoffNativeRebuildRequest{
				RootID: rootID, SessionKey: sessionKey, Agent: toAgent,
				Generation: newGen, Reason: detail,
			}); rebuildErr != nil {
				return res, fmt.Errorf("rebuild native thread: %w", rebuildErr)
			}
			cursor = 0
		}
	}

	// 5) 重新读会话：停写期间到达的新结果必须进入本次交接包。
	afterStop, err := req.Manager.Get(ctx, sessionKey, 0)
	if err != nil {
		return res, fmt.Errorf("reload session after stop: %w", err)
	}
	rebindFacts := handoffRebindFacts(report)
	packet := s.buildHandoffPacket(ctx, handoffBuildInput{
		Session: afterStop, Manager: req.Manager, Agent: toAgent, Trigger: HandoffTriggerSwitch,
		Scope: scope, Role: role, Generation: newGen,
		Providers: s.handoffProviders(), CursorSeq: cursor,
		Incremental:     cursor > 0 && !rebuilt && oldThreadID != "",
		ForceFullRecent: rebuilt || oldThreadID == "",
		FenceSeq:        fenceSeq, QuotaExhausted: req.QuotaExhausted,
		RebindFacts: rebindFacts, ExtraMissing: extraMissing, Now: now,
	})
	message := strings.TrimSpace(req.Message)
	if message == "" {
		message = "继续"
	}
	prompt := buildUserPrompt(message, ClientContext{}) + "\n\n" + renderHandoffPacket(packet)
	receipt, err := req.Runtime.DeliverPrompt(ctx, HandoffDeliveryRequest{
		RootID: rootID, SessionKey: sessionKey, Agent: toAgent, Role: role,
		Generation: newGen, Trigger: HandoffTriggerSwitch, Prompt: prompt, Packet: packet,
		RebuiltThread: rebuilt, OldBindingFenced: true,
	})
	if err != nil {
		return res, fmt.Errorf("deliver handoff: %w", err)
	}
	if !receipt.Delivered {
		detail := strings.TrimSpace(receipt.Detail)
		if detail == "" {
			detail = "delivery not confirmed"
		}
		return res, errors.New("deliver handoff: " + detail)
	}
	latestSeq := handoffMaxExchangeSeq(afterStop.Exchanges)
	agentSessionID := strings.TrimSpace(receipt.AgentSessionID)
	if agentSessionID == "" && oldThreadID != "" && !rebuilt {
		agentSessionID = oldThreadID
	}
	if err := req.Manager.UpdateAgentState(ctx, afterStop, toAgent, latestSeq, agentSessionID); err != nil {
		return res, fmt.Errorf("record target binding: %w", err)
	}

	res.Status = HandoffRebindDelivered
	res.Delivered = true
	res.RebuiltThread = rebuilt
	res.OldThreadUnreachable = oldUnreachable
	res.Packet = packet
	res.MissingEvidence = packet.MissingEvidence
	return res, nil
}

func handoffRebindFacts(report HandoffEnvironmentReport) []HandoffFactLine {
	var facts []HandoffFactLine
	for _, change := range report.UncommittedChanges {
		facts = append(facts, HandoffFactLine{Kind: "uncommitted", Text: "uncommitted_changes: " + change})
	}
	for _, proc := range report.PrivateBackgroundProcesses {
		facts = append(facts, HandoffFactLine{
			Kind: "background_process",
			Text: "background_process: pid=" + intText(proc.PID) + " name=" + proc.Name +
				" private=" + boolString(proc.Private) + " (continue supervising existing job; do not restart)",
		})
	}
	for _, writer := range report.ActiveWriters {
		facts = append(facts, HandoffFactLine{
			Kind: "old_writer",
			Text: "old_writer_stopped: id=" + writer.ID + " description=" + writer.Description,
		})
	}
	return facts
}

func handoffMaxExchangeSeq(exchanges []session.Exchange) int {
	maxSeq := 0
	for _, ex := range exchanges {
		if ex.Seq > maxSeq {
			maxSeq = ex.Seq
		}
	}
	if maxSeq == 0 {
		maxSeq = len(exchanges)
	}
	return maxSeq
}
