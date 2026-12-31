package api

import (
	"mindfs/server/internal/mindfs"
)

// 任务消息（message_queue 真值）的 WS 事件适配。task.activity.* 不再承载
// 对话流：前端收到 task.message.* 后按 task_id 重拉
// /api/tasks/{id}/messages 与 router-session/transcript。

// TaskMessagePayload 是任务消息事件的载荷：消息本体即 TaskMessage
// （id / task_id / root_id / body / state / target_kind / created_at 及
// 可选选择字段），前端按 task_id 过滤后重拉消息与转录。
type TaskMessagePayload struct {
	RootID  string             `json:"root_id,omitempty"`
	TaskID  string             `json:"task_id"`
	Message mindfs.TaskMessage `json:"message"`
}

func (p TaskMessagePayload) asMap() map[string]any {
	return map[string]any{
		"root_id": p.RootID,
		"task_id": p.TaskID,
		"message": p.Message,
	}
}

// taskMessageBroadcaster adapts mindfs.TaskMessageBroadcaster onto the
// account's WebSocket hub. Same lazy-hub resolution as the activity adapter.
type taskMessageBroadcaster struct {
	app *AppContext
}

// NewTaskMessageBroadcaster returns the production broadcaster for one
// account. It is stateless and safe to share.
func NewTaskMessageBroadcaster(app *AppContext) mindfs.TaskMessageBroadcaster {
	return taskMessageBroadcaster{app: app}
}

func (b taskMessageBroadcaster) TaskMessageQueued(message mindfs.TaskMessage) {
	if b.app == nil {
		return
	}
	b.app.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type:    EventTaskMessageQueued,
		Payload: TaskMessagePayload{RootID: message.RootID, TaskID: message.TaskID, Message: message}.asMap(),
	})
}

func (b taskMessageBroadcaster) TaskMessageCancelled(message mindfs.TaskMessage) {
	if b.app == nil {
		return
	}
	b.app.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type:    EventTaskMessageCancelled,
		Payload: TaskMessagePayload{RootID: message.RootID, TaskID: message.TaskID, Message: message}.asMap(),
	})
}
