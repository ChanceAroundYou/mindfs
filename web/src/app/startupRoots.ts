import type { ManagedRootPayload } from "./appMisc";
import type { URLState } from "./appPath";

type Root = ManagedRootPayload & { _nodeId?: string; _nodeColor?: string; _nodeName?: string };
type Listener = (node: string, roots: Root[]) => void;
export type RootLoadOptions = { force?: boolean; onNode?: Listener };

// A /dirs request can already be running when bootstrap becomes ready.
export class RootProgress {
  private results = new Map<string, Root[]>();
  private listener?: Listener;

  observe(listener?: Listener) {
    if (!listener) return;
    this.listener = listener;
    for (const [node, roots] of this.results) listener(node, roots);
  }

  report(node: string, roots: Root[]) {
    this.results.set(node, roots);
    this.listener?.(node, roots);
  }
}

export function verifiedSessionTarget(
  initial: URLState, current: URLState, node: string, roots: Root[],
) {
  if (!initial.node || !initial.root || !initial.session || initial.node !== node ||
      current.root !== initial.root || current.node !== node || current.session !== initial.session) return;
  return roots.find(root => root.id === initial.root && root._nodeId === node);
}

// Directory mtimes and sizes change constantly. Only group membership and
// display metadata can change the cross-project session list.
export function sessionRootsChanged(previous: Record<string, Root>, next: Record<string, Root>) {
  return Object.keys(previous).length !== Object.keys(next).length ||
    Object.entries(next).some(([key, item]) => {
      const before = previous[key];
      return !before || before.root_path !== item.root_path || before.display_name !== item.display_name ||
        before._nodeName !== item._nodeName || before._nodeColor !== item._nodeColor;
    });
}
