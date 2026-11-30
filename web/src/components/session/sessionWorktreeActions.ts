// 工作区面板与系统弹窗服务之间的薄层。
//
// 视图（.tsx）不许直接 import services（reviewer-architecture-rules 硬规则），而关闭
// 有未提交改动的工作区需要二次确认（no-system-dialogs 禁用 window.confirm）。
// 把这次确认放进 .ts 助手：视图 import 助手，助手 import 弹窗服务。
import { sessionService } from "../../services/session/sessionService";
import { alertDialog, confirmDialog, promptDialog } from "../../services/dialog";

/** 占用胶囊的详情弹窗：具体占用者只在用户点开时展示。 */
export function showWorktreeOccupancy(message: string): void {
  alertDialog(message);
}

/**
 * 冲突工作区不能直接 merge，但也不能把按钮禁用。改成把项目 upstream-merge skill
 * 的收尾规则发给当前会话 agent：逐 hunk 定解、禁止整体 --theirs/--ours。
 */
export function mergeWorktreeConflictPrompt(options: {
  branch: string;
  path: string;
  target: string;
  promptTemplate: string;
}): string {
  return options.promptTemplate
    .replace(/\{branch\}/g, options.branch)
    .replace(/\{path\}/g, options.path)
    .replace(/\{target\}/g, options.target);
}

export async function sendWorktreePrompt(options: {
  rootId: string;
  sessionKey: string;
  message: string;
  agent?: string;
  model?: string;
  agentMode?: string;
  failureMessage: string;
}): Promise<boolean> {
  if (!options.rootId || !options.sessionKey) {
    alertDialog(options.failureMessage);
    return false;
  }
  try {
    const sent = await sessionService.sendMessage(
      options.rootId,
      options.sessionKey,
      options.message,
      "chat",
      options.agent || "claude",
      options.model,
      options.agentMode,
    );
    if (!sent) alertDialog(options.failureMessage);
    return sent;
  } catch {
    alertDialog(options.failureMessage);
    return false;
  }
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
