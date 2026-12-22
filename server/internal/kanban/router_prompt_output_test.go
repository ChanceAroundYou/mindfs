package kanban

import (
	"strings"
	"testing"
)

// 批次 1/3（2026-12-15 收敛版，S6 更新）：Router 输出纪律与提问边界。
// - 开场保留：每次执行动作仍带一条简短开场（activity_route_opening_say 已钉）。
// - 心跳保留检查、默认不说话：删除「30 分钟必发一条 progress」的旧要求。
// - 有依据的可逆执行细节经留言答复并留痕；Router 自己的提问只能用户回答；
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

func TestRouterPromptForbidsRouterSelfAnswer(t *testing.T) {
	prompt := RouterDeveloperInstructions()
	for _, want := range []string{
		"通过留言路径直接给 worker 答复",
		"有依据",
		"用户偏好",
		"Router 不得代答或自行撤回",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("提示词缺少提问边界规则 %q", want)
		}
	}
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	tool := toolByName(t, env, "router_ask_user")
	for _, want := range []string{"不能回答自己的提问", "2–4 个", "options"} {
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
