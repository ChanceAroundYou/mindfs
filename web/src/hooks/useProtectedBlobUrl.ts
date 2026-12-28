import { useEffect, useState } from "react";
import { fetchProofProtectedBlob } from "../services/file";
import { getRootNodeId } from "../services/net/rootNode";

export function protectedBlobNode(rootId: string) {
  return getRootNodeId(rootId);
}

export function useProtectedBlobUrl(request?: {
  rootId: string;
  path: string;
  nodeId?: string;
  /** 资源版本（一般传文件的 mtime）：变化即重新拉取，不靠 LRU 碰运气。 */
  version?: string;
}): string {
  const [url, setURL] = useState("");

  useEffect(() => {
    let cancelled = false;
    let objectURL = "";
    if (!request) return undefined;
    const currentRequest = request;

    async function load() {
      try {
        const blob = await fetchProofProtectedBlob(currentRequest);
        if (cancelled) return;
        objectURL = URL.createObjectURL(blob);
        setURL(objectURL);
      } catch {
        if (!cancelled) setURL("");
      }
    }

    void load();
    return () => {
      cancelled = true;
      if (objectURL) URL.revokeObjectURL(objectURL);
    };
  }, [request?.path, request?.rootId, request?.nodeId, request?.version]);

  return url;
}
