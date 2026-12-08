import type { ActionApproval } from "../../shared/approvalTypes";

/**
 * upsertApproval 是 WS approval.created/updated 的唯一合并入口：
 * 命中的 id 原位替换，未命中的项原样保留，新 id 追加到末尾。
 *
 * 绝不整体替换列表 —— 节点失败或单条事件丢失时，整体替换会误清其它卡
 * （docs/multi-node-control-plane.md 第 6 条）。返回新数组，便于 React 感知变更。
 */
export function upsertApproval(list: ActionApproval[], incoming: ActionApproval): ActionApproval[] {
  const next = list.slice();
  const index = next.findIndex((item) => item.id === incoming.id);
  if (index >= 0) {
    next[index] = incoming;
  } else {
    next.push(incoming);
  }
  return next;
}