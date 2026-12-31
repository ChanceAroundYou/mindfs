import { ProjectChatBadge } from "../../layout/ProjectChatBadge";
import { InlineEditor } from "../common/InlineEditor";
import React from "react";
import { useBackLayer } from "../../hooks/useBackLayer";
import { ViewHeader } from "../../layout/ViewHeader";
import { useI18n } from "../../i18n";
import { SessionHeaderMenu } from "./SessionHeaderMenu";
import { SessionHistoryMenu } from "./SessionHistoryMenu";
import { SessionWorktreeButton } from "./SessionWorktreeButton";

export function SessionViewerHeader({ nodeId, interactionMode, rootId, rootColor, rootDisplayName, displayName, isDelegating, isAwaitingAnswer, onRootClick, menu, history, worktree }: any) {
  const { t } = useI18n();
  const [edit, setEdit] = React.useState<{ key: string; name: string } | null>(null);
  const editing = edit && edit.key === menu?.renameKey;
  React.useEffect(() => setEdit(null), [menu?.renameKey]);
  const accent = String(rootColor || "").trim() || "var(--accent-color)";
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
<ViewHeader padding="0 16px" style={{ position: "relative", zIndex: 10 }}>
  <h1
    style={{
      display: "flex",
      alignItems: "center",
      flexWrap: "wrap",
      columnGap: "8px",
      paddingBlock: "2px",
      fontSize: "14px",
      fontWeight: 600,
      margin: 0,
      minWidth: 0,
      flex: 1,
    }}
  >
    {!editing && rootId ? (
      <ProjectChatBadge rootId={rootId} nodeId={nodeId || undefined} rootColor={rootColor}
        rootDisplayName={rootDisplayName} onRootClick={onRootClick} />
    ) : null}
    {editing ? (
      <InlineEditor value={edit.name} label={t("sessionList.rename")} accentColor={accent}
        onChange={name => setEdit({ ...edit, name })} onCancel={() => setEdit(null)}
        onSave={async () => {
          const name = edit.name.trim();
          if (name === menu.sessionName || await menu.saveName(name) !== false) {
            setEdit(current => current?.key === edit.key ? null : current);
          }
        }} />
    ) : (displayName || hollowLabel) ? (
      <span style={{ display: "flex", alignItems: "center", gap: 8, flex: "1 1 4em", minWidth: 0 }}>
        {displayName ? <SessionTitle key={displayName} name={displayName} /> : null}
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
      </span>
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

function SessionTitle({ name }: { name: string }) {
  const label = React.useRef<HTMLSpanElement>(null);
  const popup = React.useRef<HTMLSpanElement>(null);
  const id = React.useId();
  const [clipped, setClipped] = React.useState(false);
  const [open, setOpen] = React.useState(false);
  useBackLayer(open, () => setOpen(false));

  React.useLayoutEffect(() => {
    const el = label.current!;
    const measure = () => {
      const truncated = el.scrollWidth > el.clientWidth;
      setClipped(truncated);
      if (!truncated) setOpen(false);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  React.useEffect(() => {
    if (!open) return;
    const outside = (event: Event) => {
      const target = event.target as Node;
      if (!label.current?.contains(target) && !popup.current?.contains(target)) setOpen(false);
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key === "Escape") setOpen(false);
    };
    document.addEventListener("pointerdown", outside, true);
    document.addEventListener("focusin", outside);
    document.addEventListener("keydown", escape);
    return () => {
      document.removeEventListener("pointerdown", outside, true);
      document.removeEventListener("focusin", outside);
      document.removeEventListener("keydown", escape);
    };
  }, [open]);

  return <>
    <span ref={label} role={clipped ? "button" : undefined} tabIndex={clipped ? 0 : undefined}
      aria-expanded={clipped ? open : undefined} aria-controls={open ? id : undefined}
      onClick={clipped ? () => setOpen(value => !value) : undefined}
      onKeyDown={event => {
        if (clipped && (event.key === "Enter" || event.key === " ")) {
          event.preventDefault();
          setOpen(value => !value);
        }
      }}
      style={{ minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap",
        lineHeight: "30px", cursor: clipped ? "pointer" : undefined }}>
      {name}
    </span>
    {open && <span ref={popup} id={id} style={{
      position: "absolute", top: "calc(100% + 4px)", left: 12, right: 12,
      maxWidth: 640, maxHeight: "30vh", overflowY: "auto", overscrollBehavior: "contain",
      overflowWrap: "anywhere", whiteSpace: "pre-wrap", boxSizing: "border-box",
      padding: "8px 12px", fontSize: 13, fontWeight: 600, lineHeight: 1.55,
      color: "var(--text-primary)", background: "var(--menu-bg)",
      border: "1px solid var(--menu-border)", borderRadius: 9,
      boxShadow: "0 4px 14px rgba(15, 23, 42, .12)", userSelect: "text",
    }}>{name}</span>}
  </>;
}
