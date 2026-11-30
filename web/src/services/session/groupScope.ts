// 多项目会话组的物理身份。
//
// 节点标识只是「从哪条通道拿到」：同一台 edge 的 direct 行与 relay 行各自会拿到
// 一份相同的项目根，却带不同的 _nodeId。用 _nodeId 去重会把同一个项目画两遍。
// 托管根元数据里的 root_path 才是物理项目身份：路径相同的两份根只算一个项目，
// 不同机器上的同名 rootId（路径不同）继续各算一个。
import { scopeKey } from "../../shared/scope";

export type GroupScopeInput = {
  _nodeId?: string;
  rootId?: string;
  root_id?: string;
};

function normalizedRootPath(value: unknown): string {
  // 只归一分隔符与结尾斜杠，不折大小写：Linux 上 `docs` 与 `Docs` 是两个项目；
  // Windows 两条通道读的是同一份配置，盘符/路径大小写本来就一致。
  return String(value || "")
    .trim()
    .replace(/\\/g, "/")
    .replace(/\/+$/, "");
}

export function multiProjectGroupScope(
  group: GroupScopeInput,
  roots: Record<string, any>,
): string {
  const nodeId = String(group._nodeId || "").trim();
  const rootId = String(group.rootId || group.root_id || "").trim();
  const fallback = `${nodeId}::${rootId}`;
  const meta =
    roots[scopeKey(nodeId || undefined, rootId)] || roots[rootId] || {};
  const rootPath = normalizedRootPath((meta as any).root_path);
  return rootPath ? `path:${rootId}:${rootPath}` : fallback;
}
