// relay 尾名属于控制面：名字存在主控的 edges 表里，转发按它查路由。
// 所以改名必须打页面服务器，且只有主控能改；各节点的节点表随后按同步拉回新地址。
import { protectedJSON } from "./api";
import { controlPath } from "./controlPlane";

interface RenameRelayResponse {
  name: string;
  relayUrl: string;
}

export async function renameNodeRelay(id: string, name: string): Promise<RenameRelayResponse> {
  return protectedJSON<RenameRelayResponse>(
    controlPath(`/api/nodes/${encodeURIComponent(id)}/relay-name`),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name }),
    },
  );
}