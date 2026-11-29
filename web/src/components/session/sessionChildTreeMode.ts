/**
 * G-SP：子会话树只有一个按钮、三档状态。
 *
 * 0 = 全收（默认，包括选中/运行中的父会话也不自动展开）
 * 1 = 展开按更新时间最新的 3 个
 * 2 = 全展开（已加载的全部子会话）
 *
 * 状态是纯 UI 档位，不持久化；换会话时整表清空。选中链、运行链、任务组
 * 成员身份都不参与这里，否则「默认全收」会被各种派生条件悄悄破坏。
 */
export type ChildTreeMode = 0 | 1 | 2;
export type ChildExpansionMap = Record<string, ChildTreeMode>;

type UpdatedAtLike = { updated_at?: string };

export function childTreeMode(state: ChildExpansionMap, key: string): ChildTreeMode {
  const value = Number(state[key]);
  return value === 1 || value === 2 ? value : 0;
}

export function nextChildMode(current: ChildTreeMode): ChildTreeMode {
  if (current === 0) return 1;
  if (current === 1) return 2;
  return 0;
}

export function visibleChildSessions<T extends UpdatedAtLike>(children: T[], mode: ChildTreeMode): T[] {
  if (mode === 0) return [];
  if (mode === 2) return children;
  const newestFirst = [...children].sort(
    (left, right) => (Date.parse(right.updated_at || "") || 0) - (Date.parse(left.updated_at || "") || 0),
  );
  return newestFirst.slice(0, 3);
}
