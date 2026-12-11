import { reportError } from "../services/net/error";

// 收尾/任务卡这类「标题 + 说明 + 文件清单」以前用模态对话框展示，会打断用户、
// 还要点一下才关。按产品决定统一改走 toast：同样的信息，自动消失，不拦路。
export function reportTaskNotice(title: string, message: string, details: readonly string[] = []): void {
  const lines = [title, message, ...details]
    .map((line) => String(line ?? "").trim())
    .filter((line) => line.length > 0);
  if (lines.length === 0) return;
  reportError("task.action_failed", lines.join("\n"), { severity: "warning", recoverable: false });
}