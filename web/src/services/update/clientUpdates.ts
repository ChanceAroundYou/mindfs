// 「关于」里的各客户端版本与更新入口。
//
// 版本来自每个节点的 /health：worker 不提供控制面（/api/node-info 会 403），
// 只有 /health 是所有角色都回得出来的公开端点。更新状态则只在 controller/edge
// 上可查 —— /api/app/update 在 worker 上被控制面守卫拒绝，那类节点的升级由
// 主控统一分发，前端只展示版本。
import { protectedJSON } from "../net/api";
import { appPath } from "../net/base";
import { getNodes } from "../net/nodeRegistry";
import { isSelfNodeConnection } from "../../shared/selfNodeStore";
import { normalizeNodeRole, type NormalizedNodeRole } from "../../shared/nodeRole";
import { isNewerVersion, normalizeVersionLabel } from "./appVersion";
import type { UpdateState } from "./update";

export type ClientVersionRow = {
  nodeId: string;
  name: string;
  role: NormalizedNodeRole;
  version: string;
  latestVersion: string;
  hasUpdate: boolean;
  /** 该节点支持本机在线安装（auto_update_supported）。 */
  canInstall: boolean;
  /** 拿到过 /api/app/update 的状态；false 表示只展示了版本。 */
  checked: boolean;
  reachable: boolean;
  self: boolean;
};

type HealthPayload = {
  role?: string;
  version?: string;
};

const NODE_PROBE_TIMEOUT_MS = 4000;

function withTimeout<T>(promise: Promise<T>, timeoutMs = NODE_PROBE_TIMEOUT_MS): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<T>((_resolve, reject) => {
    timer = setTimeout(() => reject(new Error("node_probe_timeout")), timeoutMs);
  });
  return Promise.race([promise, timeout]).finally(() => {
    if (timer !== undefined) clearTimeout(timer);
  });
}

export async function fetchClientVersionRows(): Promise<ClientVersionRow[]> {
  const nodes = getNodes();
  return Promise.all(
    nodes.map(async (node) => {
      const nodeId = String(node.id || "");
      const name = String(node.name || nodeId);
      let role: NormalizedNodeRole = "";
      let version = "";
      let reachable = false;
      try {
        const health = await withTimeout(protectedJSON<HealthPayload>(appPath("/health", nodeId)));
        role = normalizeNodeRole(health?.role);
        version = normalizeVersionLabel(health?.version || "");
        reachable = true;
      } catch {
        // 探测失败就按不可达展示版本未知，不影响其它节点。
      }

      let status: UpdateState | null = null;
      if (reachable && (role === "controller" || role === "edge")) {
        try {
          status = await withTimeout(protectedJSON<UpdateState>(appPath("/api/app/update", nodeId)));
          version = normalizeVersionLabel(status?.current_version || version);
        } catch {
          status = null;
        }
      }

      const latestVersion = normalizeVersionLabel(status?.latest_version || "");
      const hasUpdate =
        status?.has_update === true ||
        (!!latestVersion && !!version && isNewerVersion(latestVersion, version));
      return {
        nodeId,
        name,
        role,
        version,
        latestVersion,
        hasUpdate,
        canInstall: status?.auto_update_supported === true,
        // 没拿到 current_version 说明更新服务没配好（例如返回 {status:"idle"}），
        // 这时不能把行显示成「已是最新」——没有检查过，就只是没有结论。
        checked: status !== null && !!normalizeVersionLabel(status.current_version || ""),
        reachable,
        self: isSelfNodeConnection(node),
      };
    }),
  );
}

/** 在目标节点上执行在线更新；成功后该节点会自行重启。 */
export async function installClientUpdate(nodeId: string): Promise<void> {
  await protectedJSON(appPath("/api/app/update", nodeId), { method: "POST" });
}