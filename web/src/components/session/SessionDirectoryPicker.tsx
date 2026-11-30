import React, { useEffect, useRef } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import { LocalPanel } from "../file/ProjectAddPopover";
import { useSessionDirBrowser } from "./useSessionDirBrowser";

/**
 * 换会话工作目录的选路径弹层。
 *
 * 一个框、一个确定。浏览区复用新建项目那套 LocalPanel（同一个组件、同一个
 * /api/local_dirs 端点），但**不带它自己的外框和动作按钮**（localBare）——
 * 那是给「新建项目」的独立气泡用的，套进弹层里就成了框里框、两个确定按钮。
 * 点目录名 = 进去（不是选中），确定 = 把会话搬到我正在看的这个目录。
 *
 * 路径不存在时端点返回 404，这里就把错误显示出来、确定禁用 —— 不需要另加
 * 一个存在性检查接口。
 *
 * 刻意不复用 useProjectDirectoryBrowser：那个 hook 绑着 projectAddMode / 项目注册表刷新 /
 * 建 worktree 等一串只对「新建项目」成立的分支，在这里调它等于把那些副作用也带进来。
 * 这里只保留「浏览 + 选中一个目录」这半边。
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
  /** 传入时从面包屑下方就地展开；不传则保留原来的居中弹层。 */
  anchorRect?: DOMRect | null;
  busy: boolean;
  error: string;
  onCancel: () => void;
  onConfirm: (path: string) => void;
}) {
  const { t } = useI18n();
  const { state: localState, input, setInput, load } = useSessionDirBrowser(defaultPath, nodeId);
  const dropdownRef = useRef<HTMLDivElement | null>(null);

  const targetPath = localState.path;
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
        {/* 输入框兼作路径显示：直接粘一个路径 + Enter 加载；再按一次确认。 */}
        <input
          value={input}
          onChange={(event) => setInput(event.target.value)}
          onKeyDown={(event) => {
            if (event.key !== "Enter") return;
            const typed = input.trim();
            if (typed && typed !== localState.path) {
              void load(typed);
              return;
            }
            if (canConfirm) onConfirm(targetPath);
          }}
          onBlur={() => {
            if (input.trim() && input.trim() !== localState.path) void load(input);
          }}
          placeholder={t("session.dirPicker.placeholder")}
          aria-label={t("session.dirPicker.placeholder")}
          style={inputStyle}
        />
        <LocalPanel
          localState={localState}
          onLocalNavigate={(path) => void load(path)}
          onLocalSelect={(path) => void load(path)}
          onLocalAdd={() => undefined}
          localActionLabel=""
          localDisabledAddedRoot={false}
          localBrowseOnly={false}
          localBare
        />
        {error ? <div style={{ fontSize: "12px", color: "var(--status-bad)", overflowWrap: "anywhere" }}>{error}</div> : null}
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
  const width = Math.min(380, Math.max(260, window.innerWidth - 16));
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

const inputStyle: React.CSSProperties = {
  width: "100%",
  boxSizing: "border-box",
  borderRadius: "8px",
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "var(--text-primary)",
  fontSize: "12px",
  padding: "8px 10px",
  outline: "none",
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
