/**
 * 节点拉取失败后的自动重试节奏。
 *
 * 这三处数据面（工作台任务、托管根、多项目会话）以前只在用户手动刷新或收到 WS 事件时重拉，
 * 节点恢复后「连不上」的标记会一直挂着 —— 用户看到的是持续离线提示，实际那边早就好了。
 * 失败时按退避重拉：5s → 10s → 20s → 40s 封顶，成功即停。
 */

const RETRY_DELAYS_MS = [5000, 10000, 20000, 40000];

export function recoveryRetryDelay(attempt: number): number {
  const idx = Math.min(Math.max(0, Math.trunc(attempt)), RETRY_DELAYS_MS.length - 1);
  return RETRY_DELAYS_MS[idx];
}

/** 单个失败回合的重试计时器；同一时刻只保留一次未执行的重试。 */
export class NodeRetryTimer {
  private timer: ReturnType<typeof setTimeout> | null = null;
  private attempt = 0;

  schedule(run: () => void): void {
    this.clear();
    const delay = recoveryRetryDelay(this.attempt);
    this.attempt += 1;
    this.timer = setTimeout(() => {
      this.timer = null;
      run();
    }, delay);
  }

  /** 本轮全部成功：取消待执行的重试，并让下一次失败重新从 5s 起步。 */
  reset(): void {
    this.clear();
    this.attempt = 0;
  }

  clear(): void {
    if (this.timer !== null) clearTimeout(this.timer);
    this.timer = null;
  }
}