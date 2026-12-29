import { getSessionWindow, OPEN_SESSION_WINDOW_REUSE_MS, SESSION_WINDOW_SIZE } from "../services/session";
import { beginWindowSelection } from "../services/session/sessionWindowFetch";

// 启动恢复和普通选中共用同一个首屏请求，先于列表、Git 和本地缓存读取发出。
// 只有明确归属的持久会话才提前请求，restore 和 viewer 按本次选择复用结果。
export function warmSession(root: string, session: string, nodeId: string) {
  const selection = beginWindowSelection(root, session, nodeId);
  if (nodeId && !session.startsWith("pending-")) {
    void getSessionWindow(root, session, {
      openReader: "warm", nodeId, latest: SESSION_WINDOW_SIZE, reuseWithinMs: OPEN_SESSION_WINDOW_REUSE_MS,
    }).catch(() => undefined);
  }
  return selection;
}
