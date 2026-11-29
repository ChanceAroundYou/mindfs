// 工作区面板与系统弹窗服务之间的薄层。
//
// 视图（.tsx）不许直接 import services（reviewer-architecture-rules 硬规则），而关闭
// 有未提交改动的工作区需要二次确认（no-system-dialogs 禁用 window.confirm）。
// 把这次确认放进 .ts 助手：视图 import 助手，助手 import 弹窗服务。
import { alertDialog, confirmDialog, promptDialog } from "../../services/dialog";

/** 占用胶囊的详情弹窗：具体占用者只在用户点开时展示。 */
export function showWorktreeOccupancy(message: string): void {
  alertDialog(message);
}

export async function confirmDiscardWorktreeChanges(message: string): Promise<boolean> {
  return await confirmDialog({ message, danger: true });
}

/**
 * 物理删除的二次确认：先讲清后果，再要求逐字输入分支名（detached 时为目录名）。
 * 第一层防误点，第二层防「没看清是哪个工作区就确认」。服务端还会再校验同一个词。
 */
export async function confirmPurgeWorktree(options: {
  expected: string;
  message: string;
  prompt: string;
}): Promise<boolean> {
  if (!(await confirmDialog({ message: options.message, danger: true }))) return false;
  const answer = await promptDialog({ message: options.prompt, placeholder: options.expected });
  return (answer || "").trim() === options.expected;
}
