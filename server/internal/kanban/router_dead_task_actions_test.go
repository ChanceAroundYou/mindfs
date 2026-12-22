package kanban

import (
	"strings"
	"testing"
)

// G-WTQ（docs/plans/2026-12-19-router-led-lifecycle.md §23.2.1）：Router 不得直接
// 控制任务生命周期。旧动作 cancel_task / resume_task / pause_run 已整体删除：
// 没有任何工具产出它们，任务的取消/暂停/恢复只走用户面控制（cancel API、
// router_stop_runflow 的 pause_task、resume_runflow 的 resume_run）。
// 本测试钉住各层对这三个 kind 一律 fail closed。
func TestDeadRouterTaskControlActionsAreRejectedEverywhere(t *testing.T) {
	deadKinds := []RouterActionKind{
		RouterActionKind("cancel_task"),
		RouterActionKind("resume_task"),
		RouterActionKind("pause_run"),
	}

	// 工具层：任何工具都不得再产出这些动作。
	produced := map[string]bool{}
	for _, tool := range (&routerToolEnv{}).tools() {
		produced[tool.Action] = true
	}

	for _, kind := range deadKinds {
		t.Run(string(kind), func(t *testing.T) {
			if produced[string(kind)] {
				t.Errorf("a router tool still produces action %q", kind)
			}
			// 校验层：kind 已不认识，整条决策被拒（invalid action kind）。
			if err := validateRouterActions(nil, []RouterAction{{Kind: kind, Seq: 0}}, RouterConfig{}); err == nil ||
				!strings.Contains(err.Error(), "invalid action kind") {
				t.Errorf("validateRouterActions(%q) = %v, want invalid action kind rejection", kind, err)
			}
			// 权威层 fail closed：未知 kind 既不允许「无用户留言即执行」，
			// 也一律要求用户留言。
			if RouterActionAllowedWithoutUserMessage(kind) {
				t.Errorf("%q must not be allowed without a user message", kind)
			}
			if !RouterActionRequiresUserMessage(kind) {
				t.Errorf("%q must require a user message (fail closed)", kind)
			}
			if routeActionAllowedWithoutUserActivity(string(RouterTriggerTurnSettled), kind) {
				t.Errorf("%q must not be allowed without user activity", kind)
			}
			// 团队授权：不再映射任何 capability（校验层已先拒未知 kind）。
			if _, ok := TeamCapabilityForRouterAction(kind); ok {
				t.Errorf("%q still maps to a team capability", kind)
			}
			// 派发层：即使绕过校验直接派发，也只得到 unsupported action。
			// （applyRouteActionKind 的 default 分支，见 activity_route_dispatch.go）
		})
	}
}

// 行为：pause_task / resume_run / cancel_node / cancel_run 仍是合法 kind，
// 删除死动作不得把这些存活动作误判成 unknown。
func TestLiveRouterTaskControlKindsStayValid(t *testing.T) {
	for _, kind := range []RouterActionKind{
		RouterActionPauseTask,
		RouterActionResumeRun,
		RouterActionCancelNode,
		RouterActionCancelRun,
	} {
		err := validateRouterActions(nil, []RouterAction{{Kind: kind, Seq: 0}}, RouterConfig{})
		if err != nil && strings.Contains(err.Error(), "invalid action kind") {
			t.Errorf("%q became an invalid kind: %v", kind, err)
		}
	}
	// 权威层：cancel_node / cancel_run / resume_run 仍允许无用户留言执行；
	// pause_task 本来就不在权威表里（维持现状，不在本测试范围内改动）。
	for _, kind := range []RouterActionKind{
		RouterActionResumeRun,
		RouterActionCancelNode,
		RouterActionCancelRun,
	} {
		if !RouterActionAllowedWithoutUserMessage(kind) {
			t.Errorf("%q must stay allowed without a user message", kind)
		}
		if _, ok := TeamCapabilityForRouterAction(kind); !ok {
			t.Errorf("%q must stay mapped to a team capability", kind)
		}
	}
}
