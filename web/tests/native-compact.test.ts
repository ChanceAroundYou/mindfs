import { expect, it, vi } from "vitest";
import { NativeCompactController } from "../src/components/settings/nativeCompactController";
import { nativeCompactView } from "../src/components/agent/nativeCompactView";

it("shows status and retained byte records", () => {
  expect(nativeCompactView({status: "ready", results: 0, latest_saved_bytes: 0, total_saved_bytes: 0})).toEqual({status: "ready", count: "0", latest: "0 B", total: "0 B"});
  expect(nativeCompactView({status: "off", results: 2, latest_saved_bytes: 1024, total_saved_bytes: 2048})).toEqual({status: "off", count: "2", latest: "1 KB", total: "2 KB"});
});
it("routes reads and writes to the selected node and rolls back failures", async () => {
  const read = vi.fn().mockResolvedValue({available: true, enabled: true});
  const write = vi.fn().mockRejectedValue(new Error("failed"));
  const notify = vi.fn();
  const c = new NativeCompactController(read, write, notify, () => {});
  await c.load("fn");
  expect(read).toHaveBeenCalledWith("fn");
  await c.save("fn", false);
  expect(write).toHaveBeenCalledWith("fn", false);
  expect(c.state).toMatchObject({enabled: true, busy: false, error: "failed"});
  expect(notify).not.toHaveBeenCalled();
  write.mockResolvedValue({available: true, enabled: false});
  await c.save("fn", false);
  expect(c.state.enabled).toBe(false);
  expect(notify).toHaveBeenCalledWith("fn");
});
it("ignores stale reads across node changes and disables unavailable settings", async () => {
  let finish!: (value: {available: boolean; enabled: boolean}) => void;
  const read = vi.fn().mockImplementationOnce(() => new Promise(resolve => { finish = resolve; })).mockResolvedValue({available: false, enabled: false});
  const write = vi.fn();
  const c = new NativeCompactController(read, write, vi.fn(), () => {});
  const old = c.load("pc");
  await c.load("fn");
  finish({available: true, enabled: true});
  await old;
  await c.save("fn", true);
  expect(c.state).toMatchObject({nodeId: "fn", available: false, enabled: false});
  expect(write).not.toHaveBeenCalled();
});
it("ignores a completed write after switching nodes but notifies its original node", async () => {
  let finish!: (value: {available: boolean; enabled: boolean}) => void;
  const read = vi.fn().mockResolvedValue({available: true, enabled: true});
  const write = vi.fn().mockImplementation(() => new Promise(resolve => { finish = resolve; }));
  const notify = vi.fn();
  const c = new NativeCompactController(read, write, notify, () => {});
  await c.load("pc");
  const old = c.save("pc", false);
  expect(c.state.busy).toBe(true);
  await c.load("fn");
  finish({available: true, enabled: false});
  await old;
  expect(c.state).toMatchObject({nodeId: "fn", enabled: true, busy: false});
  expect(notify).toHaveBeenCalledWith("pc");
});
it("makes failed reads unavailable with an error", async () => {
  const c = new NativeCompactController(vi.fn().mockRejectedValue(new Error("offline")), vi.fn(), vi.fn(), () => {});
  await c.load("fn");
  expect(c.state).toMatchObject({available: false, busy: false, error: "offline"});
});
