// During discovery, the registry and root index may arrive in different renders.
// Share only the current batch. A retry, explicit refresh or account switch starts a new one.
export class OverviewBatch<T> {
  private generation?: string;
  private discovered = false;
  private requests = new Map<string, Promise<T>>();

  begin(generation: string) {
    if (generation !== this.generation) {
      this.clear();
      this.generation = generation;
    }
    const requests = this.requests;
    return (node: string, fetch: () => Promise<T>) => {
      const existing = requests.get(node);
      if (existing) return existing;
      const promise = fetch();
      requests.set(node, promise);
      return promise;
    };
  }

  // Before the first directory publication, later registry snapshots only
  // extend the same discovery. Once published, real root changes reload.
  finish(discovering: boolean) {
    if (discovering && !this.discovered) return;
    this.discovered = true;
    this.clear();
  }

  clear() {
    this.generation = undefined;
    this.requests = new Map();
  }
}
