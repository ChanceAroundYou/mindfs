package kanban

import "context"

// Project Router 3a 收据接线（G-WTQ）：项目主对话新增的用户原文、待答与
// received 收据在同一 SQLite 事务落库（commitProjectDialogMessage）。收据请求号
// 固定 dialog:<消息id>，以消息 ID 关联来源；scope 用已解析项目上下文的
// RootID/ProjectID/SessionKey，TaskID 恒空，BindingVersion 用该上下文 Revision；
// 附件只保存在 project_dialog_messages，不复制整段进收据。
//
// 历史重传（非新增）与事件、背景等非用户来源不建收据；同号重传按消息 ID 返回
// 原收据，不重置 consumed/processed/revoked；异号同文是新消息、独立收据。
// 本线只受理，不消费、不标处理，也不触发 Router。

// projectDialogInboxReceipt 是项目对话事务内的收据视图。inbox 为 nil（历史
// 重传补齐路径）时不写收据。
type projectDialogInboxReceipt struct {
	inbox          *ProjectInboxStore
	sessionKey     string
	bindingVersion int64
}

func projectDialogInboxRequestID(messageID string) string {
	return "dialog:" + messageID
}

func (r projectDialogInboxReceipt) receive(ctx context.Context, msg ProjectDialogMessage) (ProjectInboxReceipt, bool, error) {
	return r.inbox.Receive(ctx, ProjectInboxRequest{
		RequestID: projectDialogInboxRequestID(msg.ID),
		Scope: ProjectInboxScope{
			RootID:     msg.RootID,
			ProjectID:  msg.ProjectID,
			SessionKey: r.sessionKey,
			// 项目主对话不伪造 task_id。
			TaskID: "",
		},
		Body:           msg.Body,
		BindingVersion: r.bindingVersion,
	})
}
