package kanban

import (
	"strings"
	"testing"
)

// 批次 1/3（2026-12-15 收敛版）：Router 输出纪律与代答边界。
// - 开场保留：每次执行动作仍带一条简短开场（activity_route_opening_say 已钉）。
// - 心跳保留检查、默认不说话：删除「30 分钟必发一条 progress」的旧要求。
// - worker 提问先想能否代答：有依据的执行细节 Router 直接回答并留痕；
//   只有用户偏好 / 不可逆 / 额度权限类才转 Ask。
// - 进度三档读：判 worker 状态先读结果，没有结果读最近工具调用，
//   两者皆无才允许说「没动静」。

func TestRouterPromptHeartbeatChecksSilentlyByDefault(t *testing.T) {
	prompt := RouterDeveloperInstructions()
	for _, stale := range []string{"写一条简短 `progress` 作为时间线探针"} {
		if strings.Contains(prompt, stale) {
			t.Fatalf("旧心跳规则仍在：%q（心跳应保留检查、默认不说话）", stale)
		}
	}
	if !strings.Contains(prompt, "心跳回合默认静默") {
		t.Fatal("规则 18a 必须写明心跳默认静默")
	}
}

func TestRouterPromptAllowsRouterToAnswerWorkerQuestions(t *testing.T) {
	prompt := RouterDeveloperInstructions()
	for _, want := range []string{
		"Router 直接回答",
		"有依据",
		"用户偏好",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("提示词缺少代答规则 %q", want)
		}
	}
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	tool := toolByName(t, env, "router_ask_user")
	for _, want := range []string{"能判断的先直接回答", "2–4 个"} {
		if !strings.Contains(tool.Description, want) {
			t.Fatalf("router_ask_user 描述缺少 %q：%s", want, tool.Description)
		}
	}
}

func TestRouterPromptThreeTierProgressRead(t *testing.T) {
	prompt := RouterDeveloperInstructions()
	for _, want := range []string{
		"先读结果",
		"最近工具调用",
		"两者皆无",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("提示词缺少三档读规则 %q", want)
		}
	}
}
