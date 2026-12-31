import { useCallback, useRef } from "react";
import type { ManagedRootPayload } from "./appMisc";
import { reconcileConnectedRoots, RootProgress, type RootLoadOptions } from "./startupRoots";
import { loadNodeManagedRoots, reportNodeLoadFailures, syncNodeTableHealth, type NodeLoadFailure } from "./managedRootNodeHealth";
import { protectedJSON as apiProtectedJSON } from "../services/net/api";
import { appPath } from "../services/net/base";
import { bootstrapService } from "../services/net/bootstrap";
import { getNodes, migrateLegacySingleBase } from "../services/net/nodeRegistry";
import { useNodeRetry } from "../hooks/useNodeRetry";
import type { UseManagedRootsParams } from "./useManagedRootsTypes";
export function useRootReads(params: UseManagedRootsParams) {
  const { bootstrapState, managedRootsRequestRef, managedRootByKeyRef, managedRootIdsRef,
    nodeLoadFailuresRef, notifiedNodeFailuresRef, notifyNodeLoadFailedRef } = params;
  // 节点拉取失败后按退避节奏自动重跑，恢复后离线标记随之清掉；只在仍有失败时排期。
  const nodeRetry = useNodeRetry();
  const refreshManagedRootsRef = useRef<() => Promise<void>>(async () => {});

  const table = useRef("");
  const generation = useRef(0);
  const report = (failures: NodeLoadFailure[]) => {
    nodeLoadFailuresRef.current = failures;
    reportNodeLoadFailures(nodeLoadFailuresRef.current, notifiedNodeFailuresRef.current, notifyNodeLoadFailedRef.current,
      nodeRetry, () => { void refreshManagedRootsRef.current(); });
  };
  const progressRef = useRef<RootProgress | null>(null);
  const loadManagedRootPayloads = useCallback(async (opts?: RootLoadOptions) => {
    if (bootstrapService.snapshot().phase !== "ready") {
      return null;
    }
    if (!opts?.force && managedRootsRequestRef.current) {
      progressRef.current?.observe(opts?.onNode);
      return managedRootsRequestRef.current;
    }
    generation.current++;
    const progress = progressRef.current = new RootProgress();
    progress.observe(opts?.onNode);
    const request = (async () => {
      table.current = "";
      try {
        try { migrateLegacySingleBase(); } catch {}
        // 冷启动时 getNodes() 首屏只有 local，需等待服务端节点同步后再取全量。
        await syncNodeTableHealth(opts?.force);
        const nodes = getNodes();
        const preferredNode = String(opts?.preferredNode || "").trim();
        const targets = preferredNode
          ? [...nodes].sort((a, b) => Number(b.id === preferredNode) - Number(a.id === preferredNode))
          : nodes;
        if (!targets.length) {
          const dirs = await apiProtectedJSON<ManagedRootPayload[]>(appPath("/api/dirs"));
          return Array.isArray(dirs) ? dirs : [];
        }
        const nodeFailures: NodeLoadFailure[] = [];
        // 跨机器也带 user=（用户名，见 base.ts）：对方按用户名解析到它本地的账户，
        // 取到的确实是「我的」数据，不再是它主账户的回落。
        // 对方没有这个账户时服务端回 **200 空列表**（不是 404）——所以这里没有
        // 缺账户的特殊分支：空就是空，节点照常显示，只是没有项目。
        const results = await Promise.all(targets.map(async (n) => {
          const roots = await loadNodeManagedRoots(n, nodeFailures);
          if (progressRef.current === progress) progress.report(n.id, roots);
          return roots;
        }));
        if (progressRef.current !== progress) return null;
        table.current = JSON.stringify(nodes);
        report(nodeFailures);
        const flat = results.flat() as ManagedRootPayload[];
        const seen = new Set<string>();
        const deduped: ManagedRootPayload[] = [];
        for (const d of flat) { const id = String((d as any).id || ""); const nid = String((d as any)._nodeId || ""); const key = `${nid}::${id}`; if (!id || seen.has(key)) continue; seen.add(key); deduped.push(d); }
        return deduped;
      } catch {
        if (progressRef.current === progress) nodeRetry.schedule(() => void refreshManagedRootsRef.current());
        return null;
      }
    })().finally(() => {
      if (progressRef.current !== progress) return;
      progressRef.current = null;
      managedRootsRequestRef.current = null;
    });
    managedRootsRequestRef.current = request;
    return request;
  }, [bootstrapState.phase]);

  const readRefresh = useCallback(async (node?: string) => {
    let dirs: ManagedRootPayload[] | null = null;
    if (node) {
      // Wait for the first fan-out and its publication before applying a delta.
      if (managedRootsRequestRef.current) await managedRootsRequestRef.current;
      const version = generation.current;
      await syncNodeTableHealth();
      if (version !== generation.current) return;
      const nodes = getNodes();
      const target = nodes.find(n => n.id === node);
      if (target && table.current === JSON.stringify(nodes) && managedRootIdsRef.current.size) {
        const failures: NodeLoadFailure[] = [];
        const fresh = await loadNodeManagedRoots(target, failures);
        if (version !== generation.current) return;
        if (table.current === JSON.stringify(getNodes())) {
          report([...nodeLoadFailuresRef.current.filter(f => f.id !== node), ...failures]);
          dirs = reconcileConnectedRoots(nodes, managedRootByKeyRef.current, node, fresh, failures.length > 0);
        }
      }
    }
    return dirs ?? loadManagedRootPayloads();
  }, [loadManagedRootPayloads]);
  return { loadManagedRootPayloads, readRefresh, refreshManagedRootsRef };
}
