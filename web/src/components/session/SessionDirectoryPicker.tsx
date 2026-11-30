import React, { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import { useSessionDirBrowser } from "./useSessionDirBrowser";

/**
 * 换会话工作目录的就地选路径列表。
 *
 * 当前路径已经画在面板的紧凑面包屑上，这里不再重复一层面包屑，也不给自由输入框：
 * 展开后只有当前目录的同级条目和底部确认。点名称 = 选中这个目录，点右箭头 = 进去
 * 继续找；确定 = 把会话搬到选中的目录。
 *
 * 路径不存在时 /api/local_dirs 返回 404，错误原样显示且确定禁用。
 */
export function SessionDirectoryPicker({
  nodeId,
  defaultPath,
  anchorRect,
  busy,
  error,
  onCancel,
  onConfirm,
}: {
  nodeId?: string;
  defaultPath: string;
  /** 传入时从面包屑下方就地展开；不传则保留居中的兜底弹层。 */
  anchorRect?: DOMRect | null;
  busy: boolean;
  error: string;
  onCancel: () => void;
  onConfirm: (path: string) => void;
}) {
  const { t } = useI18n();
  const { state: localState, load } = useSessionDirBrowser(defaultPath, nodeId);
  const dropdownRef = useRef<HTMLDivElement | null>(null);
  const [selectedPath, setSelectedPath] = useState("");

  // 进入新目录后要清掉上一层的选中，否则确定会把会话搬到一个看不见的旧路径。
  useEffect(() => {
    setSelectedPath("");
  }, [localState.path]);

  const targetPath = selectedPath || localState.path;
  const canConfirm = !busy && !localState.loading && !localState.error && !!targetPath;

  useEffect(() => {
    if (!anchorRect) return;
    const onPointerDown = (event: PointerEvent) => {
      if (!dropdownRef.current?.contains(event.target as Node)) onCancel();
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") onCancel();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [anchorRect, onCancel]);

  const content = (
    <div
      ref={dropdownRef}
      style={anchorRect ? dropdownStyle(anchorRect) : panelStyle}
      onClick={(event) => event.stopPropagation()}
    >
      <div style={{ display: "flex", flexDirection: "column", maxHeight: "240px", overflow: "auto" }}>
        {localState.loading ? (
          <div style={{ fontSize: "12px", color: "var(--text-secondary)", padding: "8px 10px" }}>
            {t("sessionWorktree.loading")}
          </div>
        ) : null}
        {localState.items.map((item) => {
          const selected = selectedPath === item.path;
          return (
            <div
              key={item.path}
              style={{
                display: "flex",
                alignItems: "center",
                gap: "6px",
                width: "100%",
                borderRadius: "8px",
                background: selected ? "var(--selection-bg)" : "transparent",
              }}
            >
              <button
                type="button"
                disabled={!item.is_dir}
                aria-label={item.name}
                title={item.name}
                onClick={() => setSelectedPath(item.path)}
                style={{
                  flex: 1,
                  minWidth: 0,
                  border: "1px solid transparent",
                  background: "transparent",
                  borderRadius: "8px",
                  padding: "8px 10px",
                  cursor: item.is_dir ? "pointer" : "default",
                  textAlign: "left",
                  fontSize: "12px",
                  color: "var(--text-primary)",
                  opacity: item.is_dir ? 1 : 0.55,
                }}
              >
                <span style={{ display: "block", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                  {item.name}
                </span>
              </button>
              {item.is_dir ? (
                <button
                  type="button"
                  aria-label={t("session.dirPicker.enter")}
                  title={t("session.dirPicker.enter")}
                  onClick={() => {
                    setSelectedPath("");
                    void load(item.path);
                  }}
                  style={{
                    width: "28px",
                    height: "28px",
                    border: "none",
                    background: "transparent",
                    color: "var(--text-secondary)",
                    borderRadius: "8px",
                    display: "inline-flex",
                    alignItems: "center",
                    justifyContent: "center",
                    cursor: "pointer",
                    flexShrink: 0,
                  }}
                >
                  <svg
                    width="14"
                    height="14"
                    viewBox="0 0 24 24"
                    fill="none"
                    stroke="currentColor"
                    strokeWidth="2.5"
                    strokeLinecap="round"
                    strokeLinejoin="round"
                  >
                    <polyline points="9 18 15 12 9 6" />
                  </svg>
                </button>
              ) : null}
            </div>
          );
        })}
      </div>
      {error ? (
        <div style={{ fontSize: "12px", color: "var(--status-bad)", overflowWrap: "anywhere" }}>{error}</div>
      ) : null}
      <div style={{ display: "flex", justifyContent: "flex-end", gap: "8px" }}>
        <button type="button" onClick={onCancel} style={secondaryButtonStyle}>
          {t("common.cancel")}
        </button>
        <button
          type="button"
          disabled={!canConfirm}
          onClick={() => onConfirm(targetPath)}
          style={{
            ...primaryButtonStyle,
            opacity: canConfirm ? 1 : 0.5,
            cursor: canConfirm ? "pointer" : "not-allowed",
          }}
        >
          {busy ? t("session.dirPicker.moving") : t("session.dirPicker.confirm")}
        </button>
      </div>
    </div>
  );

  if (anchorRect) return createPortal(content, document.body);
  return (
    <div style={overlayStyle} onClick={onCancel}>
      {content}
    </div>
  );
}

function dropdownStyle(anchorRect: DOMRect): React.CSSProperties {
  const width = Math.min(anchorRect.width, window.innerWidth - 16);
  const left = Math.max(8, Math.min(anchorRect.left, window.innerWidth - width - 8));
  const top = Math.max(8, anchorRect.bottom + 6);
  return {
    ...panelStyle,
    position: "fixed",
    left,
    top,
    zIndex: 1001,
    width,
    maxWidth: "calc(100vw - 16px)",
    maxHeight: Math.max(220, window.innerHeight - top - 12),
    overflow: "auto",
  };
}

const overlayStyle: React.CSSProperties = {
  position: "fixed",
  inset: 0,
  zIndex: 1001,
  display: "flex",
  alignItems: "center",
  justifyContent: "center",
  padding: "16px",
  background: "rgba(15, 23, 42, 0.42)",
};

const panelStyle: React.CSSProperties = {
  width: "360px",
  maxWidth: "calc(100vw - 32px)",
  padding: "12px",
  borderRadius: "14px",
  border: "1px solid var(--border-color)",
  background: "var(--menu-bg)",
  color: "var(--text-primary)",
  boxShadow: "0 18px 48px rgba(15, 23, 42, 0.24)",
  display: "flex",
  flexDirection: "column",
  gap: "10px",
};

const primaryButtonStyle: React.CSSProperties = {
  border: "none",
  background: "var(--accent-color)",
  color: "#fff",
  borderRadius: "8px",
  padding: "8px 14px",
  fontSize: "12px",
  fontWeight: 600,
};

const secondaryButtonStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "var(--text-primary)",
  borderRadius: "8px",
  padding: "8px 14px",
  fontSize: "12px",
  cursor: "pointer",
};
