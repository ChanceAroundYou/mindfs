import type { NativeCompactSettings } from "../../services/agent/nativeCompact";
type State = NativeCompactSettings & { nodeId: string; busy: boolean; error: string };

export class NativeCompactController {
  state: State = { nodeId: "", available: false, enabled: false, busy: true, error: "" };
  private generation = 0;
  constructor(
    private read: (node: string) => Promise<NativeCompactSettings>,
    private write: (node: string, enabled: boolean) => Promise<NativeCompactSettings>,
    private notify: (node: string) => void,
    private changed: () => void,
  ) {}
  private update(state: Partial<State>) { this.state = { ...this.state, ...state }; this.changed(); }
  dispose() { this.generation++; }
  async load(nodeId: string) {
    const generation = ++this.generation;
    this.update({ nodeId, available: false, enabled: false, busy: true, error: "" });
    try {
      const result = await this.read(nodeId);
      if (generation === this.generation) this.update({ ...result, busy: false });
    } catch (error) {
      if (generation === this.generation) this.update({ busy: false, error: String((error as Error)?.message || error) });
    }
  }
  async save(nodeId: string, enabled: boolean) {
    if (this.state.nodeId !== nodeId || this.state.busy || !this.state.available) return;
    const generation = this.generation;
    this.update({ busy: true, error: "" });
    try {
      const result = await this.write(nodeId, enabled);
      this.notify(nodeId);
      if (generation === this.generation) this.update({ ...result, busy: false });
    } catch (error) {
      if (generation === this.generation) this.update({ busy: false, error: String((error as Error)?.message || error) });
    }
  }
}
