import { useEffect, useState } from "react";
import { fetchNativeCompact, notifyNativeCompact, saveNativeCompact } from "../../services/agent/nativeCompact";
import { getActiveNode, getNodeById, getSelfNodeId } from "../../services/net/nodeRegistry";
import { NativeCompactController } from "./nativeCompactController";

export function useNativeCompact(nodeId?: string | null) {
  const selectedNode = nodeId || getActiveNode()?.id || getSelfNodeId();
  const [, render] = useState(0);
  const [controller] = useState(() => new NativeCompactController(fetchNativeCompact, saveNativeCompact, notifyNativeCompact, () => render(n => n + 1)));
  useEffect(() => { void controller.load(selectedNode); return () => controller.dispose(); }, [controller, selectedNode]);
  return {
    selectedNode, nodeName: getNodeById(selectedNode)?.name,
    state: controller.state, current: controller.state.nodeId === selectedNode,
    save: (enabled: boolean) => controller.save(selectedNode, enabled),
  };
}
