import { appPath } from "../services/net/base";
import { protectedJSON } from "../services/net/api";
import { getNodes, isSelfNodeConnection, learnNodeInstanceId } from "../services/net/nodeRegistry";

// 启动时把每台非本机节点的控制面身份学一次（/health 的 instanceId）。
//
// 节点行是用户手工加的（id 是随机 uuid），而 relay 只知道设备的 instance_id；
// 不学身份，同一台机器就会以「直连行 + relay 行」两行并存 —— relay 接通后
// 共享节点表多出一条 `relay:*` 就是这么来的。学到之后按 instanceId 合并，
// relay 只作为该行的兜底通道。
//
// 不能「失败一次就永久放弃」：edge 的直连入口可能暂时不可达，而 relay 行随后才
// 出现在节点表里。失败/超时只记录本次尝试时间，节点表变化时允许冷却后重试；
// 成功后 instanceId 已写回，下一轮自然不再探测。
export const NODE_IDENTITY_RETRY_MS = 5000;

const probedAt = new Map<string, number>();

type ProbeAttempts = Map<string, number>;

export function recordIdentityProbeAttempt(
  id: string,
  now = Date.now(),
  attempts: ProbeAttempts = probedAt,
): void {
  attempts.set(String(id).trim(), now);
}

export function shouldProbeNodeIdentity(
  node: { id?: string; instanceId?: string; role?: string } | null | undefined,
  now = Date.now(),
  retryMs = NODE_IDENTITY_RETRY_MS,
  attempts: ProbeAttempts = probedAt,
): boolean {
  const id = String(node?.id || "").trim();
  if (!id || isSelfNodeConnection(node) || String(node?.instanceId || "").trim()) return false;
  const last = attempts.get(id);
  return last === undefined || now - last >= retryMs;
}

export async function learnNodeIdentitiesOnce(timeoutMs = 4000): Promise<void> {
  const now = Date.now();
  const targets = getNodes().filter((node) => shouldProbeNodeIdentity(node, now));
  await Promise.all(
    targets.map(async (node) => {
      recordIdentityProbeAttempt(node.id);
      let timer = 0;
      try {
        const payload = await Promise.race([
          protectedJSON<{ instanceId?: string }>(appPath("/health", node.id)),
          new Promise<null>((resolve) => {
            timer = window.setTimeout(() => resolve(null), timeoutMs);
          }),
        ]);
        const instanceId = String(payload?.instanceId || "").trim();
        if (instanceId) {
          learnNodeInstanceId(node.id, instanceId);
          probedAt.delete(node.id);
        }
      } catch {
        // 离线/旧版本/worker 不上报：保留尝试时间，节点表变化时冷却后重试。
      } finally {
        if (timer) window.clearTimeout(timer);
      }
    }),
  );
}
