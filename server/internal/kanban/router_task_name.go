package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// routerTaskNameMaxUnits 是任务名的显示单位上限。口径与前端原有的默认标题
// 一致：中文按字、连续的英文/数字按 1 个单位，其余非空白字符各算 1 个。
const routerTaskNameMaxUnits = 10

// routerTaskNameUnits 数一个任务名占多少显示单位。
func routerTaskNameUnits(name string) int {
	units := 0
	inWord := false
	for _, r := range name {
		switch {
		case unicode.IsSpace(r):
			inWord = false
		case isRouterTaskNameWordRune(r):
			if !inWord {
				units++
				inWord = true
			}
		default:
			units++
			inWord = false
		}
	}
	return units
}

func isRouterTaskNameWordRune(r rune) bool {
	if r > unicode.MaxASCII {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '+' || r == '#' || r == '-'
}

// normalizeRouterTaskName 去掉包裹引号、收拢空白、剥掉结尾的省略号：任务名
// 是标签，不是被截断的正文。
func normalizeRouterTaskName(name string) string {
	out := strings.Join(strings.Fields(name), " ")
	out = strings.Trim(out, `"'“”‘’「」『』`)
	out = strings.TrimSpace(out)
	for {
		trimmed := strings.TrimSuffix(out, "…")
		trimmed = strings.TrimSuffix(trimmed, "...")
		trimmed = strings.TrimSpace(trimmed)
		if trimmed == out {
			break
		}
		out = trimmed
	}
	return strings.Trim(out, `"'“”‘’「」『』`)
}

// renameTaskTool 是 update_task 当前唯一落地的属性：任务命名。任务属性面后续
// 扩展时在这里加参数，动作派发仍按 RouterActionKind 走。
func (e *routerToolEnv) renameTaskTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_update_task",
		Object: RouterToolTask,
		Action: "rename_task",
		Description: "修改任务属性。当前支持 name：任务还没有名字时，把任务的首条用户留言概括成任务名" +
			"（不超过 10 个显示单位：中文按字，连续英文/数字算 1 个）。" +
			"这是元数据动作，不代替执行；已有名字的任务与后续留言不要调用，用户起过的名字不会被覆盖。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"name": map[string]any{"type": "string", "minLength": 1, "maxLength": 80},
		}, []string{"name"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			name := normalizeRouterTaskName(args.Name)
			if name == "" {
				return "", errors.New("name required")
			}
			if units := routerTaskNameUnits(name); units > routerTaskNameMaxUnits {
				return "", fmt.Errorf("任务名有 %d 个显示单位，超过上限 %d（中文按字、连续英文/数字算 1 个）；请概括后再调用，或不再命名", units, routerTaskNameMaxUnits)
			}
			if e.brief == nil {
				return "", errors.New("update_task requires a task brief")
			}
			// 名字只从用户留言概括；事件回合没有「首条留言」可概括，别让它把
			// 整条决策拖成 rejected。
			if e.brief.Trigger.Kind != RouterTriggerUserMessage {
				return "", errors.New("update_task name only runs on a user message turn")
			}
			if strings.TrimSpace(e.brief.Task.Name) != "" {
				return "", errors.New("任务已有名字，不覆盖")
			}
			// 只允许用**首条**留言命名：前面的回合失败后任务可能还没名字，
			// 这时后来的「继续」不是任务主题，不能拿它当名字。
			if e.store != nil && e.brief.Task.ID != "" {
				items, err := NewActivityStore(e.store.db).List(ctx, e.brief.Task.ID)
				if err != nil {
					return "", fmt.Errorf("load task activities: %w", err)
				}
				userMessages := 0
				for _, item := range items {
					if item != nil && item.Type == ActivityTypeUserMessage {
						userMessages++
					}
				}
				if userMessages > 1 {
					return "", errors.New("只有任务的首条用户留言能命名")
				}
			}
			return e.record(RouterAction{Kind: RouterActionRenameTask, TaskName: name})
		},
	}
}
