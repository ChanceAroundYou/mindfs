package actionclass

import (
	"context"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
)

type fakeOwnership struct {
	mandates     map[string]Mandate
	prohibitions []Prohibition
	err          error
}

func ownershipKey(actor ManagedActor, projectID string) string {
	return actor.UserID + "|" + projectID
}

func (f *fakeOwnership) ResolveMandate(_ context.Context, q MandateQuery) (Mandate, error) {
	if f == nil {
		return Mandate{}, ErrOwnershipUnavailable
	}
	if f.err != nil {
		return Mandate{}, f.err
	}
	m, ok := f.mandates[ownershipKey(q.Actor, q.Target.ProjectRef.ProjectID)]
	if !ok {
		return Mandate{}, ErrMandateMissing
	}
	return m, nil
}

func (f *fakeOwnership) ActiveProhibitions(_ context.Context, _ MandateQuery) ([]Prohibition, error) {
	if f == nil {
		return nil, ErrOwnershipUnavailable
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.prohibitions, nil
}

type fakeConsumed struct{ id string }

func (f fakeConsumed) ApprovalConsumed(_ context.Context, approvalID string) (bool, error) {
	return approvalID == f.id, nil
}

type matrixEnv struct {
	pm   *controlsync.ProjectMap
	refA controlsync.ProjectRef
	refB controlsync.ProjectRef
	now  time.Time
}

func newMatrixEnv(t *testing.T) *matrixEnv {
	t.Helper()
	pm, err := controlsync.NewProjectMapAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	refA, err := pm.RegisterRoot(controlsync.RootObservation{NodeID: "nodeA", RootID: "rootA", RootInstance: "instA1", Name: "projA"})
	if err != nil {
		t.Fatal(err)
	}
	refB, err := pm.RegisterRoot(controlsync.RootObservation{NodeID: "nodeB", RootID: "rootB", RootInstance: "instB1", Name: "projB"})
	if err != nil {
		t.Fatal(err)
	}
	return &matrixEnv{pm: pm, refA: refA, refB: refB, now: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
}

func (e *matrixEnv) authorizer(ownership OwnershipResolver) *Authorizer {
	a := NewAuthorizer(e.pm, ownership)
	a.Now = func() time.Time { return e.now }
	return a
}

func (e *matrixEnv) decide(t *testing.T, ownership OwnershipResolver, req Request) Decision {
	t.Helper()
	return e.authorizer(ownership).Authorize(context.Background(), req)
}

func matrixActor(role ActorRole, node, root, session, task string) ManagedActor {
	user, source := "user-"+string(role), SourceManagedToken
	if role == RoleOperator {
		user, source = "admin", SourceOperatorAuth
	}
	if role == RoleLocalCLI {
		source = SourceLoopbackCLI
	}
	return ManagedActor{
		UserID: user, Role: role, NodeID: node, RootID: root,
		SessionKey: session, TaskID: task, Source: source, Resolved: true,
	}
}

func matrixTarget(ref controlsync.ProjectRef, node, root, session, task string) Target {
	return Target{ProjectRef: ref, NodeID: node, RootID: root, SessionKey: session, TaskID: task, State: TargetActive}
}

func broadOwnership(actor ManagedActor, projectID string, generation, version int64) *fakeOwnership {
	return &fakeOwnership{mandates: map[string]Mandate{
		ownershipKey(actor, projectID): {
			ActorID: actor.UserID, ProjectID: projectID, Role: actor.Role,
			Generation: generation, DecisionVersion: version, Scopes: []string{"*"},
		},
	}}
}

func wantCode(t *testing.T, got Decision, allowed bool, code Code) {
	t.Helper()
	if got.Allowed != allowed || got.Code != code {
		t.Fatalf("decision = allowed=%v code=%s blockers=%v message=%q; want allowed=%v code=%s",
			got.Allowed, got.Code, got.Blockers, got.Message, allowed, code)
	}
}

func blockError(msg string) *fakeOwnership {
	return &fakeOwnership{err: ErrOwnershipUnavailable}
}

func validApproval(t *testing.T, req Request, generation, version int64, now time.Time) *ApprovalBinding {
	t.Helper()
	digest, err := ParamsDigest(req.Parameters)
	if err != nil {
		t.Fatal(err)
	}
	return &ApprovalBinding{
		ApprovalID: "ap-1", ActorKey: req.Actor.Key(), SubjectUserID: req.Actor.UserID,
		TargetNode: req.Target.NodeID, ProjectID: req.Target.ProjectRef.ProjectID,
		RootID: req.Target.ProjectRef.RootID, RootInstance: req.Target.ProjectRef.RootInstance,
		Action: req.Action, ParamsDigest: digest, DecisionVersion: version, MandateGeneration: generation,
		ApprovedBy: "admin", ApprovedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
	}
}

func TestLCAuthorityMatrix(t *testing.T) {
	env := newMatrixEnv(t)
	takeoverReq := func() Request {
		actor := matrixActor(RoleChat, "nodeA", "rootA", "s1", "taskA")
		return Request{Actor: actor, Action: ActionTaskTakeover, DecisionVersion: 7,
			Target: matrixTarget(env.refA, "nodeA", "rootA", "s2", "taskB")}
	}

	t.Run("普通接管与越界读取需要有效委托", func(t *testing.T) {
		req := takeoverReq()
		wantCode(t, env.decide(t, nil, req), false, CodeOwnershipUnavailable)
		own := broadOwnership(req.Actor, env.refA.ProjectID, 3, 7)
		got := env.decide(t, own, req)
		wantCode(t, got, true, CodeAllow)
		if got.MandateGeneration != 3 || got.DecisionVersion != 7 {
			t.Fatalf("decision versions not propagated: %+v", got)
		}
		// 只有映射不是许可：缺 scope 的委托仍被拒绝。
		own.mandates[ownershipKey(req.Actor, env.refA.ProjectID)] = Mandate{
			ActorID: req.Actor.UserID, ProjectID: env.refA.ProjectID, Role: RoleChat,
			Generation: 3, DecisionVersion: 7, Scopes: []string{ScopeRead},
		}
		wantCode(t, env.decide(t, own, req), false, CodeScopeViolation)

		read := Request{Actor: matrixActor(RoleChat, "nodeA", "rootA", "s1", ""), Action: ActionRead,
			Target: matrixTarget(env.refB, "nodeA", "rootB", "sB", "")}
		wantCode(t, env.decide(t, nil, read), false, CodeOwnershipUnavailable)
		readOwn := broadOwnership(read.Actor, env.refB.ProjectID, 1, 1)
		readOwn.mandates[ownershipKey(read.Actor, env.refB.ProjectID)] = Mandate{
			ActorID: read.Actor.UserID, ProjectID: env.refB.ProjectID, Role: RoleChat,
			Generation: 1, DecisionVersion: 1, Scopes: []string{ScopeManage},
		}
		wantCode(t, env.decide(t, readOwn, read), false, CodeScopeViolation)
		readOwn = broadOwnership(read.Actor, env.refB.ProjectID, 1, 1)
		wantCode(t, env.decide(t, readOwn, read), true, CodeAllow)
	})

	t.Run("手工创建任务与跨节点访问", func(t *testing.T) {
		create := Request{Actor: matrixActor(RoleChat, "nodeA", "rootA", "s1", ""), Action: ActionTaskCreate,
			Target: Target{NodeID: "nodeA", RootID: "rootA", State: TargetActive}}
		wantCode(t, env.decide(t, nil, create), true, CodeAllow)

		cross := Request{Actor: matrixActor(RoleChat, "nodeA", "rootA", "s1", ""), Action: ActionTaskMessage,
			Target: matrixTarget(env.refB, "nodeB", "rootB", "sB", "taskB")}
		wantCode(t, env.decide(t, nil, cross), false, CodeOwnershipUnavailable)
		own := broadOwnership(cross.Actor, env.refB.ProjectID, 2, 5)
		got := env.decide(t, own, cross)
		wantCode(t, got, true, CodeAllow)
		if got.NeedsApproval {
			t.Fatal("R01: cross-node alone must not add approval")
		}
	})

	t.Run("伪造来源与未解析身份", func(t *testing.T) {
		req := Request{Actor: matrixActor(RoleWorker, "nodeA", "rootA", "s1", "taskA"), Action: ActionTaskMessage,
			Target: matrixTarget(env.refA, "nodeA", "rootA", "s1", "taskA")}
		req.Claimed = &ClaimedSource{Role: string(RoleOperator)}
		wantCode(t, env.decide(t, nil, req), false, CodeOriginMismatch)
		req.Claimed = &ClaimedSource{OriginRootID: "rootB"}
		wantCode(t, env.decide(t, nil, req), false, CodeOriginMismatch)
		req.Claimed = &ClaimedSource{DecisionSource: "user_approved"}
		wantCode(t, env.decide(t, nil, req), false, CodeOriginMismatch)
		req.Claimed = nil
		req.Actor.Resolved = false
		wantCode(t, env.decide(t, nil, req), false, CodeActorUnresolved)
	})

	t.Run("项目引用只证明身份且必须可验证", func(t *testing.T) {
		actor := matrixActor(RoleOperator, "nodeA", "rootA", "s1", "")
		req := Request{Actor: actor, Action: ActionExternalPublish,
			Target: matrixTarget(env.refA, "nodeA", "rootA", "s1", "")}
		got := NewAuthorizer(nil, nil).Authorize(context.Background(), req)
		wantCode(t, got, false, CodeProjectVerifierUnavailable)

		req.Target.ProjectRef = controlsync.ProjectRef{}
		wantCode(t, env.decide(t, nil, req), false, CodeProjectRefRequired)

		bad := env.refA
		bad.RootInstance = "other-instance"
		req.Target.ProjectRef = bad
		wantCode(t, env.decide(t, nil, req), false, CodeProjectRefMismatch)

		pm2, err := controlsync.NewProjectMapAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		refC, err := pm2.RegisterRoot(controlsync.RootObservation{NodeID: "nodeC", RootID: "rootC", RootInstance: "instC1", Name: "projC"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pm2.Unbind("nodeC", "rootC"); err != nil {
			t.Fatal(err)
		}
		req.Target = matrixTarget(refC, "nodeC", "rootC", "s1", "")
		stale := NewAuthorizer(pm2, nil)
		stale.Now = func() time.Time { return env.now }
		wantCode(t, stale.Authorize(context.Background(), req), false, CodeProjectRefStale)
	})

	t.Run("终态管理允许执行需显式继续且审批不能合法化非法状态", func(t *testing.T) {
		actor := matrixActor(RoleChat, "nodeA", "rootA", "s1", "taskA")
		for _, action := range []Action{ActionTaskRename, ActionTaskArchive, ActionTaskUnarchive, ActionTaskSummarize} {
			req := Request{Actor: actor, Action: action, Target: matrixTarget(env.refA, "nodeA", "rootA", "s1", "taskA")}
			req.Target.State = TargetTerminal
			wantCode(t, env.decide(t, nil, req), true, CodeAllow)
		}
		start := Request{Actor: actor, Action: ActionTaskStart, Approval: &ApprovalBinding{ApprovalID: "fake"},
			Target: matrixTarget(env.refA, "nodeA", "rootA", "s1", "taskA")}
		start.Target.State = TargetTerminal
		wantCode(t, env.decide(t, broadOwnership(actor, env.refA.ProjectID, 1, 1), start), false, CodeTerminalRequiresExplicit)
		start.ExplicitContinue = true
		wantCode(t, env.decide(t, broadOwnership(actor, env.refA.ProjectID, 1, 1), start), true, CodeAllow)

		unknown := Request{Actor: matrixActor(RoleOperator, "nodeA", "rootA", "", ""), Action: ActionTaskStart,
			Approval: &ApprovalBinding{ApprovalID: "fake"},
			Target:   matrixTarget(env.refA, "nodeA", "rootA", "", "taskA")}
		unknown.Target.State = TargetUnknown
		wantCode(t, env.decide(t, nil, unknown), false, CodeIllegalState)
	})

	r02Actions := []Action{
		ActionTaskDelete, ActionServiceStop, ActionBillingSpend, ActionExternalPublish,
		ActionProjectDirection, ActionSecretRotate, ActionPermissionModify,
	}
	t.Run("R02 七类边界对非操作员要求用户审批且内部授权不替代", func(t *testing.T) {
		for _, action := range r02Actions {
			for _, role := range []ActorRole{RoleChat, RoleRouter, RoleWorker, RoleLocalCLI, RoleOperator} {
				actor := matrixActor(role, "nodeA", "rootA", "s1", "taskA")
				req := Request{Actor: actor, Action: action, DecisionVersion: 7,
					InternalAuthorization: true,
					Target:                matrixTarget(env.refA, "nodeA", "rootA", "s1", "taskA")}
				var own OwnershipResolver
				if role != RoleOperator {
					own = broadOwnership(actor, env.refA.ProjectID, 2, 7)
				}
				got := env.decide(t, own, req)
				switch role {
				case RoleChat, RoleRouter, RoleWorker:
					wantCode(t, got, false, CodeApprovalRequired)
					if !got.NeedsApproval {
						t.Fatalf("%s/%s: NeedsApproval false", action, role)
					}
					if len(got.Consequence) == 0 {
						t.Fatalf("%s: missing R02 consequence", action)
					}
				case RoleOperator:
					wantCode(t, got, true, CodeAllow)
				case RoleLocalCLI:
					wantCode(t, got, false, CodeOperatorRequired)
				}
			}
		}
	})

	t.Run("审批绑定主体目标动作参数版本并拒绝过期重放", func(t *testing.T) {
		actor := matrixActor(RoleWorker, "nodeA", "rootA", "s1", "taskA")
		base := Request{Actor: actor, Action: ActionExternalPublish, DecisionVersion: 7,
			Parameters: map[string]any{"channel": "prod", "version": "1.0"},
			Target:     matrixTarget(env.refA, "nodeA", "rootA", "s1", "taskA")}
		own := broadOwnership(actor, env.refA.ProjectID, 2, 7)
		base.Approval = validApproval(t, base, 2, 7, env.now)
		wantCode(t, env.decide(t, own, base), true, CodeAllow)

		cases := []struct {
			name   string
			mutate func(*Request)
			code   Code
		}{
			{"params", func(r *Request) { r.Parameters = map[string]any{"channel": "staging", "version": "1.0"} }, CodeApprovalParamsMismatch},
			{"subject", func(r *Request) { r.Approval.ActorKey = "other" }, CodeApprovalSubjectMismatch},
			{"target", func(r *Request) { r.Approval.TargetNode = "nodeB" }, CodeApprovalTargetMismatch},
			{"action", func(r *Request) { r.Approval.Action = ActionTaskDelete }, CodeApprovalActionMismatch},
			{"version", func(r *Request) { r.Approval.DecisionVersion = 6 }, CodeApprovalVersionMismatch},
			{"mandateVersion", func(r *Request) { r.Approval.MandateGeneration = 1 }, CodeApprovalVersionMismatch},
			{"expired", func(r *Request) { r.Approval.ExpiresAt = env.now }, CodeApprovalExpired},
			{"consumed", func(r *Request) { r.Approval.Consumed = true }, CodeApprovalReplayed},
			{"noUser", func(r *Request) { r.Approval.ApprovedBy = "" }, CodeApprovalInvalid},
			{"decisionStale", func(r *Request) { r.DecisionVersion = 6 }, CodeMandateStale},
		}
		for _, tc := range cases {
			req := base
			cp := *base.Approval
			req.Approval = &cp
			tc.mutate(&req)
			wantCode(t, env.decide(t, own, req), false, tc.code)
		}
		consumed := env.authorizer(own)
		consumed.Approvals = fakeConsumed{id: "ap-1"}
		wantCode(t, consumed.Authorize(context.Background(), base), false, CodeApprovalReplayed)
	})

	t.Run("禁令与委托过期撤销同样拒绝", func(t *testing.T) {
		actor := matrixActor(RoleChat, "nodeA", "rootA", "s1", "taskA")
		req := Request{Actor: actor, Action: ActionTaskMessage, DecisionVersion: 3,
			Target: matrixTarget(env.refA, "nodeA", "rootA", "s2", "taskB")}
		own := broadOwnership(actor, env.refA.ProjectID, 1, 3)
		own.prohibitions = []Prohibition{{ProjectID: env.refA.ProjectID, Action: ActionTaskMessage,
			TaskID: "taskB", Generation: 1, Active: true, Reason: "user stopped"}}
		wantCode(t, env.decide(t, own, req), false, CodeProhibited)

		own.prohibitions = nil
		m := own.mandates[ownershipKey(actor, env.refA.ProjectID)]
		m.Revoked = true
		own.mandates[ownershipKey(actor, env.refA.ProjectID)] = m
		wantCode(t, env.decide(t, own, req), false, CodeMandateStale)
		m.Revoked = false
		m.ExpiresAt = env.now
		own.mandates[ownershipKey(actor, env.refA.ProjectID)] = m
		wantCode(t, env.decide(t, own, req), false, CodeMandateStale)

		// Worker 普通写仍允许且必须审计；未知动作 fail-closed。
		worker := matrixActor(RoleWorker, "nodeA", "rootA", "s1", "taskA")
		ok := Request{Actor: worker, Action: ActionTaskMessage,
			Target: matrixTarget(env.refA, "nodeA", "rootA", "s1", "taskA")}
		got := env.decide(t, nil, ok)
		wantCode(t, got, true, CodeAllow)
		if !got.AuditRequired {
			t.Fatal("worker write must be audited")
		}
		unknown := ok
		unknown.Action = Action("does.not.exist")
		wantCode(t, env.decide(t, nil, unknown), false, CodeUnknownAction)
	})

	t.Run("1b 未接入时缺权拒绝并保留待接点", func(t *testing.T) {
		req := takeoverReq()
		a := NewAuthorizer(env.pm, nil)
		wantCode(t, a.Authorize(context.Background(), req), false, CodeOwnershipUnavailable)
		wantCode(t, env.decide(t, blockError("down"), req), false, CodeOwnershipUnavailable)
	})
}
