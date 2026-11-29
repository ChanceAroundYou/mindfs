// 工作区面板与系统弹窗服务之间的薄层。
//
// 视图（.tsx）不许直接 import services（reviewer-architecture-rules 硬规则），而关闭
// 有未提交改动的工作区需要二次确认（no-system-dialogs 禁用 window.confirm）。
// 把这次确认放进 .ts 助手：视图 import 助手，助手 import 弹窗服务。
import { confirmDialog } from "../../services/dialog";

export async function confirmDiscardWorktreeChanges(message: string): Promise<boolean> {
  return await confirmDialog({ message, danger: true });
}