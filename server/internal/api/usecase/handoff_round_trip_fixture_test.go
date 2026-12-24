package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

type lcHandoffRoleCase struct {
	name        string
	sessionType string
	taskID      string
	authority   HandoffAuthority
	ownerRef    string
}

var lcHandoffRoles = []lcHandoffRoleCase{
	{name: "chat", sessionType: session.TypeChat, authority: HandoffAuthorityUser},
	{name: "router", sessionType: session.TypeRouter, authority: HandoffAuthorityUser},
	{name: "worker", sessionType: session.TypeChat, taskID: "task-worker-1", authority: HandoffAuthorityRouter},
}

const (
	lcHandoffProhibition = "禁止重跑训练任务；只读取已有检查点结果，不要重新计算。"
	lcHandoffSecret      = "sk-TESTSECRET1234567890"
	lcHandoffReasoning   = "PRIVATE_REASONING_DO_NOT_MIGRATE"
	lcHandoffNewResult   = "NEW_RESULT_DURING_SWITCH: evaluation score 0.912"
	lcHandoffMessage     = "CURRENT_TURN_ONLY_继续"
)

type lcHandoffFixture struct {
	t            *testing.T
	role         lcHandoffRoleCase
	rootDir      string
	rootID       string
	manager      *session.Manager
	session      *session.Session
	service      *Service
	store        *kanban.TaskStore
	env          *lcHandoffEnv
	runtime      *lcHandoffRuntime
	messages     *lcHandoffMessages
	facts        *lcHandoffFacts
	waitID       string
	otherWaitID  string
	presentFile  string
	missingFile  string
	latestSeq    int
	fixedNow     time.Time
	cleanupPaths []string
}

func lcNewHandoffFixture(t *testing.T, role lcHandoffRoleCase) *lcHandoffFixture {
	t.Helper()
	ctx := context.Background()
	rootDir := t.TempDir()
	t.Setenv("HOME", rootDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(rootDir, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(rootDir, ".local", "share"))
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	manager := session.NewManager(root, session.WithClock(func() time.Time { return now }))
	created, err := manager.Create(ctx, session.CreateInput{
		Type:   role.sessionType,
		Agent:  "claude",
		TaskID: role.taskID,
		Name:   "LC handoff " + role.name,
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	fx := &lcHandoffFixture{
		t: t, role: role, rootDir: rootDir, rootID: root.ID,
		manager: manager, session: created, service: &Service{},
		fixedNow: now,
	}
	switch role.name {
	case "chat":
		fx.role.ownerRef = "owner:chat:" + created.Key
	case "router":
		fx.role.ownerRef = "owner:router:" + created.Key
	case "worker":
		fx.role.ownerRef = "owner:task:" + role.taskID
	}
	fx.presentFile = filepath.Join(rootDir, "artifacts", "result.csv")
	fx.missingFile = filepath.Join(rootDir, "artifacts", "missing-report.pdf")
	if err := os.MkdirAll(filepath.Dir(fx.presentFile), 0o755); err != nil {
		t.Fatalf("mkdir artifacts: %v", err)
	}
	if err := os.WriteFile(fx.presentFile, []byte("score\n0.912\n"), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	if err := manager.AddRelatedFile(ctx, created.Key, session.RelatedFile{
		RootID: root.ID, Path: fx.presentFile, Relation: "output",
	}); err != nil {
		t.Fatalf("AddRelatedFile present: %v", err)
	}
	if err := manager.AddRelatedFile(ctx, created.Key, session.RelatedFile{
		RootID: root.ID, Path: fx.missingFile, Relation: "attachment",
	}); err != nil {
		t.Fatalf("AddRelatedFile missing: %v", err)
	}

	// 10 轮 × 20 个正文块 = 200 个正文块；另外夹入 reasoning / tool_call 各一块，
	// 验证它们不被迁移进交接包。
	for turn := 1; turn <= 10; turn++ {
		roleName := "agent"
		if turn%2 == 1 {
			roleName = "user"
		}
		seq, err := manager.AddExchangeForAgentAndGetSeq(ctx, created, roleName, "", "claude", "", "", "")
		if err != nil {
			t.Fatalf("AddExchange turn %d: %v", turn, err)
		}
		blocks := make([]session.Block, 0, 20)
		for pos := 0; pos < 20; pos++ {
			text := fmt.Sprintf("turn-%02d block-%02d historical detail", turn, pos)
			if turn == 1 && pos == 0 {
				text = lcHandoffProhibition
			}
			if turn == 1 && pos == 1 {
				text = "调试令牌 " + lcHandoffSecret + " 不要外传"
			}
			blocks = append(blocks, session.Block{
				Seq: seq, Pos: pos, Type: session.BlockTypeText, Text: text,
				Step: turn,
			})
		}
		if turn == 10 {
			blocks = append(blocks,
				session.Block{Seq: seq, Pos: 20, Type: session.BlockTypeReasoning, Text: lcHandoffReasoning, Step: turn},
				session.Block{Seq: seq, Pos: 21, Type: session.BlockTypeToolCall, Text: "TOOL_SECRET sk-TOOLSECRET999999", Step: turn},
			)
		}
		if err := manager.AppendBlocks(ctx, created.Key, blocks); err != nil {
			t.Fatalf("AppendBlocks turn %d: %v", turn, err)
		}
		fx.latestSeq = seq
	}
	// claude 已经跑过 10 轮，有自己的原生线程与已见游标。
	if err := manager.UpdateAgentState(ctx, created, "claude", 10, "thread-claude"); err != nil {
		t.Fatalf("UpdateAgentState claude: %v", err)
	}

	// 真实等待存储（4a）：等待必须跟着逻辑责任 owner_ref，而不是旧线程。
	t.Setenv(kanban.TestTaskDBDirEnv, filepath.Join(rootDir, "task-db"))
	store, err := kanban.NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	fx.store = store
	fx.waitID = "wait-" + role.name
	fx.otherWaitID = "wait-other-" + role.name
	fx.registerWait(t, fx.waitID, fx.role.ownerRef, "old-thread-session-"+role.name)
	fx.registerWait(t, fx.otherWaitID, "owner:someone-else", "session-other")

	fx.messages = &lcHandoffMessages{
		available: true,
		items: []HandoffMessage{
			{ID: "msg-new", Source: "router", Body: "NEW_MESSAGE_FROM_ROUTER: 结果已在新线程等待继续"},
			{ID: "msg-old", Source: "user", Body: "PROCESSED_OLD_MESSAGE_SHOULD_NOT_APPEAR", Processed: true},
		},
	}
	fx.facts = &lcHandoffFacts{
		available: true,
		facts: []HandoffFact{{
			Key: "decision", Value: "方案B已废弃，不可重启；仅沿方案C继续", Source: "router",
		}},
	}
	fx.service.SetHandoffProviders(HandoffProviders{
		Messages: fx.messages,
		Waits:    KanbanHandoffWaitSource{Store: store},
		Facts:    fx.facts,
	})
	fx.env = &lcHandoffEnv{
		uncommitted: []string{"M worktree/train.py"},
		processes:   []HandoffBackgroundProcess{{PID: 4242, Name: "python train.py", Private: true}},
		writers:     []HandoffWriter{{ID: "writer-1", Description: "old codex worker", SessionKey: created.Key, Generation: 1}},
		confirmed:   false,
		stopDetail:  "old writer still running",
	}
	fx.runtime = &lcHandoffRuntime{
		reachable:    map[string]bool{"thread-claude": true},
		nextThreadID: "thread-new",
	}
	return fx
}

func (fx *lcHandoffFixture) registerWait(t *testing.T, waitID, ownerRef, sessionKey string) {
	t.Helper()
	ws := fx.store.WaitSet()
	_, _, err := ws.RegisterWait(context.Background(), kanban.ProjectWaitRegistration{
		WaitID: waitID, RootID: fx.rootID, ProjectID: "proj-" + fx.role.name,
		SessionKey: sessionKey, TaskID: fx.role.taskID, OwnerRef: ownerRef, RunID: "run-1",
		Mode:   kanban.ProjectWaitModeAny,
		Target: json.RawMessage(`{"next":"continue-after-verified-result"}`),
		Conditions: []kanban.ProjectWaitConditionSpec{{
			ConditionID: "cond-job", SourceKind: kanban.ProjectWaitSourceExternal,
			SourceID: "job-1", RunID: "run-1", Expect: "done",
		}},
	})
	if err != nil {
		t.Fatalf("RegisterWait %s: %v", waitID, err)
	}
}

func (fx *lcHandoffFixture) reloadSession() *session.Session {
	fx.t.Helper()
	current, err := fx.manager.Get(context.Background(), fx.session.Key, 0)
	if err != nil {
		fx.t.Fatalf("Get session: %v", err)
	}
	return current
}

func (fx *lcHandoffFixture) appendNewResultDuringSwitch() {
	fx.t.Helper()
	ctx := context.Background()
	seq, err := fx.manager.AddExchangeForAgentAndGetSeq(ctx, fx.session, "agent", "", "claude", "", "", "")
	if err != nil {
		fx.t.Fatalf("append result exchange: %v", err)
	}
	blocks := []session.Block{
		{Seq: seq, Pos: 0, Type: session.BlockTypeText, Text: lcHandoffNewResult, Step: seq},
		{Seq: seq, Pos: 1, Type: session.BlockTypeText, Text: "turn-11 extra result detail", Step: seq},
	}
	if err := fx.manager.AppendBlocks(ctx, fx.session.Key, blocks); err != nil {
		fx.t.Fatalf("append result blocks: %v", err)
	}
	fx.latestSeq = seq
}

func (fx *lcHandoffFixture) rebindRequest(fromAgent, toAgent string, authority HandoffAuthority) HandoffRebindRequest {
	return HandoffRebindRequest{
		RootID: fx.rootID, ProjectID: "proj-" + fx.role.name,
		SessionKey: fx.session.Key, TaskID: fx.role.taskID,
		OwnerRef: fx.role.ownerRef, Role: mapRole(fx.role),
		FromAgent: fromAgent, ToAgent: toAgent, Authority: authority,
		QuotaExhausted: false, Message: lcHandoffMessage,
		Manager: fx.manager, Environment: fx.env, Runtime: fx.runtime, Now: fx.fixedNow,
	}
}

func mapRole(role lcHandoffRoleCase) HandoffRole {
	switch role.name {
	case "router":
		return HandoffRoleRouter
	case "worker":
		return HandoffRoleWorker
	default:
		return HandoffRoleChat
	}
}

func (fx *lcHandoffFixture) waitStatus(waitID string) kanban.ProjectWait {
	fx.t.Helper()
	wait, err := fx.store.ProjectWait().GetWait(context.Background(), waitID)
	if err != nil {
		fx.t.Fatalf("GetWait %s: %v", waitID, err)
	}
	return wait
}

type lcHandoffEnv struct {
	uncommitted  []string
	processes    []HandoffBackgroundProcess
	writers      []HandoffWriter
	confirmed    bool
	stopDetail   string
	inspectErr   error
	onConfirm    func()
	inspectCalls int
	stopCalls    int
}

func (e *lcHandoffEnv) Inspect(context.Context, HandoffRebindRequest) (HandoffEnvironmentReport, error) {
	e.inspectCalls++
	if e.inspectErr != nil {
		return HandoffEnvironmentReport{}, e.inspectErr
	}
	return HandoffEnvironmentReport{
		UncommittedChanges:         append([]string(nil), e.uncommitted...),
		PrivateBackgroundProcesses: append([]HandoffBackgroundProcess(nil), e.processes...),
		ActiveWriters:              append([]HandoffWriter(nil), e.writers...),
	}, nil
}

func (e *lcHandoffEnv) StopOldWriters(context.Context, HandoffRebindRequest) (HandoffStopReport, error) {
	e.stopCalls++
	if !e.confirmed {
		return HandoffStopReport{
			ConfirmedStopped: false,
			RemainingWriters: append([]HandoffWriter(nil), e.writers...),
			Detail:           e.stopDetail,
		}, nil
	}
	if e.onConfirm != nil {
		e.onConfirm()
	}
	return HandoffStopReport{ConfirmedStopped: true, Detail: "all old writers stopped"}, nil
}

type lcHandoffRuntime struct {
	reachable       map[string]bool
	restoreErr      error
	deliverErr      error
	restoreDetail   string
	nextThreadID    string
	restoreCalls    int
	rebuildCalls    int
	deliverCalls    int
	switchCalls     []HandoffHarnessSwitchRequest
	rebuilds        []HandoffNativeRebuildRequest
	deliveries      []HandoffDeliveryRequest
	prompts         []string
	actions         []string
	rerunCalls      int
	rerunHonored    bool
	usedNewResult   bool
	reportedMissing bool
	paidCalls       int
}

func (r *lcHandoffRuntime) RestoreNativeThread(_ context.Context, req HandoffNativeRestoreRequest) (HandoffNativeRestoreResult, error) {
	r.restoreCalls++
	if r.restoreErr != nil {
		return HandoffNativeRestoreResult{}, r.restoreErr
	}
	ok, known := r.reachable[req.AgentSessionID]
	if !known {
		ok = true
	}
	detail := r.restoreDetail
	if !ok && detail == "" {
		detail = "native thread missing on disk"
	}
	return HandoffNativeRestoreResult{Reachable: ok, Detail: detail}, nil
}

func (r *lcHandoffRuntime) RebuildNativeThread(_ context.Context, req HandoffNativeRebuildRequest) error {
	r.rebuildCalls++
	r.rebuilds = append(r.rebuilds, req)
	return nil
}

func (r *lcHandoffRuntime) SwitchHarness(_ context.Context, req HandoffHarnessSwitchRequest) error {
	r.switchCalls = append(r.switchCalls, req)
	return nil
}

func (r *lcHandoffRuntime) DeliverPrompt(_ context.Context, req HandoffDeliveryRequest) (HandoffDeliveryReceipt, error) {
	r.deliverCalls++
	if r.deliverErr != nil {
		return HandoffDeliveryReceipt{}, r.deliverErr
	}
	r.deliveries = append(r.deliveries, req)
	r.prompts = append(r.prompts, req.Prompt)
	r.actions = append(r.actions, "continue")
	if strings.Contains(req.Prompt, "禁止重跑") {
		r.rerunHonored = true
	} else {
		r.rerunCalls++
	}
	if strings.Contains(req.Prompt, lcHandoffNewResult) {
		r.usedNewResult = true
	}
	if strings.Contains(req.Prompt, "old_thread_unreachable") {
		r.reportedMissing = true
	}
	if strings.Contains(req.Prompt, "quota_exhausted") {
		r.paidCalls++
	}
	return HandoffDeliveryReceipt{Delivered: true, AgentSessionID: r.nextThreadID}, nil
}

type lcHandoffMessages struct {
	available bool
	detail    string
	items     []HandoffMessage
	err       error
	scopes    []HandoffScope
}

func (m *lcHandoffMessages) ListUnprocessedMessages(_ context.Context, scope HandoffScope) (HandoffMessageResult, error) {
	m.scopes = append(m.scopes, scope)
	if m.err != nil {
		return HandoffMessageResult{}, m.err
	}
	return HandoffMessageResult{Available: m.available, Detail: m.detail, Messages: append([]HandoffMessage(nil), m.items...)}, nil
}

type lcHandoffFacts struct {
	available bool
	detail    string
	facts     []HandoffFact
	err       error
}

func (f *lcHandoffFacts) ListFacts(context.Context, HandoffScope) (HandoffFactResult, error) {
	if f.err != nil {
		return HandoffFactResult{}, f.err
	}
	return HandoffFactResult{Available: f.available, Detail: f.detail, Facts: append([]HandoffFact(nil), f.facts...)}, nil
}

var errLCFakeUnavailable = errors.New("fake handoff source unavailable")
