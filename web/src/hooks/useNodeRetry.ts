import { useEffect, useRef } from "react";
import { NodeRetryTimer } from "../services/net/nodeRetry";

/**
 * 节点拉取失败的退避重试计时器：组件卸载时自动清掉未执行的重试。
 * 调用方只在「本轮仍有失败」时 schedule、全部成功时 reset。
 */
export function useNodeRetry(): { schedule: (run: () => void) => void; reset: () => void; clear: () => void } {
  const ref = useRef<NodeRetryTimer | null>(null);
  if (!ref.current) ref.current = new NodeRetryTimer();
  useEffect(() => () => { ref.current?.clear(); }, []);
  return {
    schedule: (run: () => void) => ref.current?.schedule(run),
    reset: () => ref.current?.reset(),
    clear: () => ref.current?.clear(),
  };
}