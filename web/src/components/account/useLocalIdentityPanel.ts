import React from "react";
import { useI18n } from "../../i18n/index";
import { appPath } from "../../services/net/base";
import { APIError, protectedJSON } from "../../services/net/api";
import { confirmDialog } from "../../services/dialog";
import { normalizeNodeRole, type NormalizedNodeRole } from "../../shared/nodeRole";

/**
 * 本机身份区的逻辑层：读取回环限定的 `/local/api/*`，承担配置档切换与重启动作。
 * view 只通过 props 渲染，不直接碰 service。
 */

type Phase = "loading" | "ready" | "hidden";

type LocalStatus = {
  profile?: {
    name?: string;
    explicit?: boolean;
  };
  state?: {
    last_error?: string;
  };
  role?: string;
  legacy_role?: string;
  busy?: boolean;
  restart?: {
    requires_manual?: boolean;
  };
  controller_url?: string;
};

type LocalProfile = {
  name?: string;
  active?: boolean;
};

/** activate / restart 的响应体：两者共用的字段决定提示该说「已发起重启」还是「需要手动重启」。 */
type LocalActionResult = {
  restart_requested?: boolean;
  restarting?: boolean;
  requires_manual?: boolean;
};

function needsManualRestart(result: LocalActionResult): boolean {
  return Boolean(result.requires_manual || (result.restart_requested && !result.restarting));
}

export type LocalIdentityProfile = {
  name: string;
  active: boolean;
};

export type LocalIdentityPanelState = {
  visible: boolean;
  role: NormalizedNodeRole;
  profileName: string;
  controllerURL: string;
  consoleHref: string;
  lastError: string;
  explicit: boolean;
  busy: boolean;
  requiresManual: boolean;
  profiles: LocalIdentityProfile[];
  pendingAction: string;
  notice: string;
  actionError: string;
  switchingDisabled: boolean;
  switchProfile: (name: string) => Promise<void>;
  restart: () => Promise<void>;
};

const LOCAL_WRITE_HEADERS = {
  "Content-Type": "application/json",
  "X-MindFS-Local": "1",
};

export function useLocalIdentityPanel(): LocalIdentityPanelState {
  const { t } = useI18n();
  const [phase, setPhase] = React.useState<Phase>("loading");
  const [status, setStatus] = React.useState<LocalStatus | null>(null);
  const [profiles, setProfiles] = React.useState<LocalIdentityProfile[]>([]);
  const [pendingAction, setPendingAction] = React.useState("");
  const [notice, setNotice] = React.useState("");
  const [actionError, setActionError] = React.useState("");

  React.useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const [statusPayload, profilesPayload] = await Promise.all([
          protectedJSON<LocalStatus>(appPath("/local/api/status")),
          protectedJSON<{ profiles?: LocalProfile[] }>(appPath("/local/api/profiles")),
        ]);
        if (cancelled) return;
        setStatus(statusPayload);
        const list = Array.isArray(profilesPayload?.profiles) ? profilesPayload.profiles : [];
        setProfiles(
          list
            .map((p) => ({ name: String(p?.name || "").trim(), active: Boolean(p?.active) }))
            .filter((p) => p.name !== ""),
        );
        setPhase("ready");
      } catch {
        // 403/404：远程访问或旧版本没有本地管理接口；网络失败同理 —— 一律静默隐藏，
        // 不用错误条打扰用户。
        if (!cancelled) setPhase("hidden");
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  const role = normalizeNodeRole(status?.role || status?.legacy_role);
  const profileName = String(status?.profile?.name || "").trim();
  const controllerURL = String(status?.controller_url || "").trim();
  const lastError = String(status?.state?.last_error || "").trim();
  const explicit = Boolean(status?.profile?.explicit);
  const busy = Boolean(status?.busy);
  const requiresManual = Boolean(status?.restart?.requires_manual);
  const switchingDisabled = explicit || pendingAction !== "";

  const describeError = (e: unknown): string => {
    if (e instanceof APIError && (e.status === 409 || e.status === 422 || e.status === 400)) {
      return String(e.message || t("deviceIdentity.unavailable"));
    }
    return t("deviceIdentity.unavailable");
  };

  const switchProfile = async (name: string): Promise<void> => {
    if (!name || pendingAction) return;
    const ok = await confirmDialog({ message: t("deviceIdentity.confirmSwitch", { name }) });
    if (!ok) return;
    setPendingAction(name);
    setNotice("");
    setActionError("");
    try {
      const result = await protectedJSON<LocalActionResult>(appPath("/local/api/profiles/activate"), {
        method: "POST",
        headers: LOCAL_WRITE_HEADERS,
        // 确认框已经警告回合会中断；busy 时按后端约定强制切换，否则 409 会让 UI 永远切不动。
        body: JSON.stringify({ name, force: Boolean(status?.busy), restart: true }),
      });
      setNotice(needsManualRestart(result) ? t("deviceIdentity.restartNeeded") : t("deviceIdentity.switched"));
    } catch (e) {
      setActionError(describeError(e));
    } finally {
      setPendingAction("");
    }
  };

  const restart = async (): Promise<void> => {
    if (pendingAction) return;
    const ok = await confirmDialog({ message: t("deviceIdentity.confirmRestart") });
    if (!ok) return;
    setPendingAction("__restart__");
    setNotice("");
    setActionError("");
    try {
      const result = await protectedJSON<LocalActionResult>(appPath("/local/api/restart"), {
        method: "POST",
        headers: LOCAL_WRITE_HEADERS,
        body: JSON.stringify({ reason: "local identity panel" }),
      });
      setNotice(needsManualRestart(result) ? t("deviceIdentity.restartNeeded") : t("deviceIdentity.switched"));
    } catch (e) {
      setActionError(describeError(e));
    } finally {
      setPendingAction("");
    }
  };

  return {
    visible: phase === "ready",
    role,
    profileName,
    controllerURL,
    consoleHref: appPath("/local/"),
    lastError,
    explicit,
    busy,
    requiresManual,
    profiles,
    pendingAction,
    notice,
    actionError,
    switchingDisabled,
    switchProfile,
    restart,
  };
}