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
import {
  isNewerVersion,
  normalizeVersionLabel,
  resolveBuildDrift,
  type BuildDrift,
} from "./appVersion";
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
  /** 成功拿到过最新发布版本；false 表示没有检查结论，不能显示「已是最新」。 */
  checked: boolean;
  /** 与可达节点里最新构建的差距；不可达行不参与比较。 */
  drift: BuildDrift;
  /** 可达节点里最新的构建版本（drift=behind 时展示）。 */
  newestVersion: string;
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
  const rows = await Promise.all(
    nodes.map(async (node): Promise<ClientVersionRow> => {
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
        // current_version 在服务创建时就写好了，检查失败也会有；只有拿到
        // latest_version 才说明发布检查真的成功过，否则没有结论。
        checked: !!latestVersion,
        drift: "unknown",
        newestVersion: "",
        reachable,
        self: isSelfNodeConnection(node),
      };
    }),
  );

  // 每个节点各自与 GitHub 发布比只能回答「有没有更新发布」：同一 tag 下的
  // 两个本机构建（0.5.7-4000-314-g… / 0.5.7-4000-287-g…）发布身份相同，
  // 都会得出「已是最新」。节点之间谁最新要按完整构建比较。
  const fleet = rows.filter((row) => row.reachable && row.version).map((row) => row.version);
  return rows.map((row) => {
    if (!row.reachable || !row.version) {
      return row;
    }
    const { drift, newest } = resolveBuildDrift(row.version, fleet);
    return { ...row, drift, newestVersion: newest };
  });
}

/** 在目标节点上执行在线更新；成功后该节点会自行重启。 */
export async function installClientUpdate(nodeId: string): Promise<void> {
  await protectedJSON(appPath("/api/app/update", nodeId), { method: "POST" });
}