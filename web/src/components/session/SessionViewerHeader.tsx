import { ProjectNavigation } from "../../layout/ProjectNavigation";
import { InlineEditor } from "../common/InlineEditor";
import React from "react";
import { ViewHeader } from "../../layout/ViewHeader";
import { rootBadgeButtonStyle } from "../../shared/rootBadgeStyle";
import { useI18n } from "../../i18n";
import { SessionHeaderMenu } from "./SessionHeaderMenu";
import { SessionHistoryMenu } from "./SessionHistoryMenu";
import { SessionWorktreeButton } from "./SessionWorktreeButton";

export function SessionViewerHeader({ nodeId, interactionMode, rootId, rootColor, rootDisplayName, displayName, isDelegating, isAwaitingAnswer, onRootClick, menu, history, worktree }: any) {
  const projects = React.useContext(ProjectNavigation);
  const { t } = useI18n();
  const [edit, setEdit] = React.useState<{ key: string; name: string } | null>(null);
  const editing = edit && edit.key === menu?.renameKey;
  React.useEffect(() => setEdit(null), [menu?.renameKey]);
  const accent = String(rootColor || "").trim() || "var(--accent-color)";
  const projectChatLabel = projects && rootId ? t("pr.openMainChat", { project: rootDisplayName || rootId }) : undefined;
  // 两档空心共用同一个灯形态，只有文案不同（等回答 = 轮到你说话；委托 = 等子代理）。
  const hollowLabel = isAwaitingAnswer
    ? t("session.awaitingAnswer")
    : isDelegating
      ? t("session.subagentRunning")
      : "";
  return (
// CUSTOM(G-MA)：标题栏**不要**设 user-select:none —— 只要标题栏里有一块不可选区域，
// 拖选正文向上越过它、浏览器又在自动滚动时，Chromium 会静默清空整个选区
// （实测：最后一次 mousemove 还有 582 字，抬手时已是 0，且不发 selectionchange）。
// 所以越界的选区一律交给 useSelectionContainment 在抬手时拉回正文：
// 拖选过程中标题可能短暂高亮，松手后选区和复制结果只剩正文。
<ViewHeader padding="0 16px" style={{ zIndex: 10 }}>
  <h1
    style={{
      display: "flex",
      alignItems: "center",
      gap: "8px",
      fontSize: "14px",
      fontWeight: 600,
      margin: 0,
      minWidth: 0,
      flex: 1,
    }}
  >
    {!editing && rootId ? (
      <button
        type="button"
        title={projectChatLabel}
        aria-label={projectChatLabel}
        onClick={() => projects ? projects.chat(rootId, nodeId || projects.node) : onRootClick?.(rootId)}
        style={{
          ...rootBadgeButtonStyle,
          background: "var(--node-badge-bg)",
          color: String(rootColor || "").trim() || "var(--text-primary)",
          flexShrink: 0,
          maxWidth: "40%", display: "inline-flex", alignItems: "center", gap: 4,
          cursor: projects || onRootClick ? "pointer" : "default",
        }}
      >
        <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{rootDisplayName || rootId}</span>
        {projects && (
          <svg aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none"
            stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" strokeLinecap="round" style={{ flexShrink: 0 }}>
            <path d="M6 3h12a4 4 0 0 1 4 4v7a4 4 0 0 1-4 4h-8l-6 4v-5a4 4 0 0 1-2-3V7a4 4 0 0 1 4-4Z" />
            <path d="M12 7v3m-5 4v-4h10v4" />
          </svg>
        )}
      </button>
    ) : null}
    {editing ? (
      <InlineEditor value={edit.name} label={t("sessionList.rename")}
        onChange={name => setEdit({ ...edit, name })} onCancel={() => setEdit(null)}
        onSave={async () => {
          const name = edit.name.trim();
          if (name === menu.sessionName || await menu.saveName(name) !== false) {
            setEdit(current => current?.key === edit.key ? null : current);
          }
        }} />
    ) : <span
      style={{
        minWidth: 0,
        overflow: "hidden",
        textOverflow: "ellipsis",
        whiteSpace: "nowrap",
      }}
    >
      {displayName}
    </span>}
    {/* 委托中/等回答：与列表点、底部文案同一形态（空心、不闪），切会话不抖。 */}
    {hollowLabel ? (
      <span
        aria-label={hollowLabel}
        title={hollowLabel}
        style={{
          width: "8px",
          height: "8px",
          borderRadius: "999px",
          flexShrink: 0,
          boxSizing: "border-box",
          border: `1.5px solid ${accent}`,
          background: "transparent",
        }}
      />
    ) : null}
  </h1>
  {/* ⋯ 在 h1 之后：h1 撑满剩余宽度，菜单就贴在标题栏最右。
      移动端 ViewHeader 会把 children 收进中间弹性容器，于是排布是
      「⋯ 再外侧才是侧栏三横」，与文件面板逐字一致。 */}
  {/* clock 按钮（用户消息摘要）在 ⋯ 菜单左侧，紧贴。 */}
  {/* 工作区按钮在 clock 左侧：先于 history，再是 ⋯。 */}
  {!editing && worktree ? <SessionWorktreeButton control={worktree} /> : null}
  {!editing && history ? <SessionHistoryMenu {...history} /> : null}
  {!editing && menu ? <SessionHeaderMenu {...menu} onRename={() => {
    if (menu.saveName) setEdit({ key: menu.renameKey, name: menu.sessionName || "" });
    else menu.onRename?.();
  }} /> : null}
</ViewHeader>
  );
}
