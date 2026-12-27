import type { fetchTaskIndex } from "./crud";

type Change = { deleted: boolean };
type Flight = { rootId: string; nodeId: string; changes: Map<string, Change> };
const active = new Set<Flight>();

/** Track only changes while an index request is in flight. */
export function beginTaskIndex(rootId: string, nodeId?: string) {
  const flight: Flight = { rootId, nodeId: nodeId || "", changes: new Map() };
  active.add(flight);
  return {
    reconcile(result: Awaited<ReturnType<typeof fetchTaskIndex>>) {
      const tasks = result.tasks.filter((task) => !flight.changes.has(task.id));
      const details = result.details?.filter((detail) => !flight.changes.has(detail.task.id));
      const keepIds = tasks.map((task) => task.id);
      for (const [id, change] of flight.changes) if (!change.deleted) keepIds.push(id);
      return { tasks, details, keepIds };
    },
    close() { active.delete(flight); },
  };
}

/** An unknown event node conservatively applies to every matching root. */
export function invalidateTaskIndex(rootId: string, taskId: string, deleted = false, nodeId = ""): void {
  for (const flight of active) {
    if (flight.rootId !== rootId || (nodeId && flight.nodeId && nodeId !== flight.nodeId)) continue;
    flight.changes.set(taskId, { deleted });
  }
}
