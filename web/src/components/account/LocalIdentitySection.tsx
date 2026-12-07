import React from "react";
import { useI18n } from "../../i18n/index";
import { Button } from "../common/Button";
import { normalizeNodeRole, type NormalizedNodeRole } from "../../shared/nodeRole";
import { useLocalIdentityPanel } from "./useLocalIdentityPanel";

/**
 * 本机身份摘要：/local/api/* 已做回环守卫，能拿到状态就说明在本机页面上。
 * 这里只展示身份与 /local/ 入口；档位切换、重启、交接统一在 /local/ 回环控制台，
 * 避免与 React 设置页再维护一套并存逻辑（未配对/待初始化 edge 也不能被误隐藏）。
 */
export function LocalIdentitySection(): React.ReactElement | null {
  const { t } = useI18n();
  const panel = useLocalIdentityPanel();

  // 403/404/网络失败时 hook 会静默 hidden；不额外依赖 node-info 身份判定门控。
  if (!panel.visible) return null;

  const role: NormalizedNodeRole = normalizeNodeRole(panel.role);
  const roleLabel =
    role === "controller"
      ? t("nodeManager.roleController")
      : role === "edge"
        ? t("nodeManager.roleEdge")
        : role === "worker"
          ? t("nodeManager.workerNode")
          : t("nodeManager.online");

  return (
    <div
      className="mb-4 rounded-lg border p-4"
      style={{ borderColor: "var(--border-color)", background: "color-mix(in srgb, var(--panel-bg) 82%, var(--text-primary) 3%)" }}
    >
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="text-sm font-medium" style={{ color: "var(--text-primary)" }}>{t("deviceIdentity.title")}</div>
          <div className="mt-1 text-xs" style={{ color: "var(--text-secondary)" }}>{t("deviceIdentity.subtitle")}</div>
        </div>
        <span
          className="inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px]"
          style={{ borderColor: "var(--border-color)", background: "var(--panel-bg)", color: "var(--text-secondary)" }}
        >
          {roleLabel}
        </span>
      </div>

      <div className="mt-3 grid grid-cols-1 gap-2 text-xs sm:grid-cols-2">
        <div className="rounded-md border px-3 py-2" style={{ borderColor: "var(--border-color)", background: "var(--panel-bg)" }}>
          <div className="text-[10px] uppercase tracking-wide" style={{ color: "var(--text-secondary)" }}>{t("deviceIdentity.current")}</div>
          <div className="mt-1 font-medium" style={{ color: "var(--text-primary)" }}>
            {panel.profileName || t("deviceIdentity.unnamed")}
          </div>
        </div>
        <div className="rounded-md border px-3 py-2" style={{ borderColor: "var(--border-color)", background: "var(--panel-bg)" }}>
          <div className="text-[10px] uppercase tracking-wide" style={{ color: "var(--text-secondary)" }}>{t("deviceIdentity.roleLabel")}</div>
          <div className="mt-1 font-medium" style={{ color: "var(--text-primary)" }}>{roleLabel}</div>
        </div>
      </div>

      {panel.controllerURL ? (
        <div className="mt-3 rounded-md border px-3 py-2 text-xs" style={{ borderColor: "var(--border-color)", background: "var(--panel-bg)" }}>
          <div className="text-[10px] uppercase tracking-wide" style={{ color: "var(--text-secondary)" }}>{t("deviceIdentity.controllerUrl")}</div>
          <div className="mt-1 break-all" style={{ color: "var(--text-primary)" }}>{panel.controllerURL}</div>
        </div>
      ) : null}

      <div className="mt-3 flex flex-wrap items-center gap-3">
        <Button
          type="button"
          variant="secondary"
          onClick={() => {
            window.open(panel.consoleHref, "_blank", "noopener,noreferrer");
          }}
        >
          {t("deviceIdentity.openConsole")}
        </Button>
        <span className="text-[11px]" style={{ color: "var(--text-secondary)" }}>{t("deviceIdentity.openConsoleHint")}</span>
      </div>
    </div>
  );
}
