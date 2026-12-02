// 远程角色切换：指令经主控的 relay 控制通道下发，目标节点按角色选自己的
// 有效配置档并重启。切 controller 不走这个接口（见 nodeManager 的接管流程）。
import { protectedJSON } from "./api";
import { controlPath } from "./controlPlane";

export interface RoleSwitchResult {
  ok: boolean;
  /** 指令已送达但目标没来得及回执（切换会重启进程）。 */
  pending?: boolean;
  message?: string;
  restarting?: boolean;
  /** 配置档已切换，但目标机器的重启方式需要人工操作。 */
  manual?: boolean;
}

export function switchNodeRole(
  id: string,
  role: "worker" | "edge",
  force = false,
): Promise<RoleSwitchResult> {
  return protectedJSON<RoleSwitchResult>(
    controlPath(`/api/nodes/${encodeURIComponent(id)}/role`),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ role, force }),
    },
  );
}