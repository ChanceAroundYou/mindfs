import { afterEach, expect, it, vi } from "vitest";
import { uploadFiles } from "../src/services/upload";
import { downloadFile } from "../src/services/platform/download";
import { syncRoutes } from "../src/services/net/nodeFailover";

vi.mock("../src/services/net/base", () => ({
  appURL: (path: string, query: URLSearchParams) => "https://node.test" + path + "?" + query,
}));
vi.mock("../src/i18n/index", () => ({ translateNow: (key: string) => key }));
afterEach(() => {
  syncRoutes([]);
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

const params = { rootId: "r", nodeId: "n", path: "LICENSE" };
const file = new File(["abc"], "clip.mp4");
function native() {
  const bridge = { download: vi.fn(), saveBase64: vi.fn(() => "") };
  vi.stubGlobal("window", { MindFSNativeDownload: bridge, location: { protocol: "https:" } });
  vi.stubGlobal("document", {});
  vi.stubGlobal(
    "FileReader",
    class {
      result = "data:text/plain;base64,YQ==";
      readAsDataURL() {
        (this as any).onload();
      }
    },
  );
  return bridge;
}
it("retries only an unacknowledged part and retains the receipt key", async () => {
  const calls: URL[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const u = new URL(url);
    calls.push(u);
    const stage = u.searchParams.get("stage");
    if (stage === "start") return Response.json({ offset: 0 });
    if (stage === "part") {
      expect(await (init.body as Blob).text()).toBe("abc");
      if (calls.length === 2) throw new TypeError("lost");
      return Response.json({ offset: 3 });
    }
    return Response.json({ files: [{ name: file.name, path: file.name, size: 3 }] });
  });
  const progress: number[] = [];
  await uploadFiles({ ...params, files: [file], onProgress: (p) => progress.push(p.percent) });
  expect(calls.map((u) => u.searchParams.get("stage"))).toEqual(["start", "part", "part", "finish"]);
  expect(new Set(calls.map((u) => u.searchParams.get("transfer"))).size).toBe(1);
  expect(progress.filter((n) => n === 100)).toHaveLength(1);
});
it("cancels without replay", async () => {
  const controller = new AbortController();
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  controller.abort();
  await expect(uploadFiles({ ...params, files: [file], signal: controller.signal })).rejects.toMatchObject({
    name: "AbortError",
  });
  expect(fetch).not.toHaveBeenCalled();
});
it("never retries a rejected upload", async () => {
  const fetch = vi.fn(async () => new Response("too large", { status: 413 }));
  vi.stubGlobal("fetch", fetch);
  await expect(uploadFiles({ ...params, files: [file] })).rejects.toThrow("413");
  expect(fetch).toHaveBeenCalledOnce();
});
it("reads the same version after a dropped range and never delegates a URL", async () => {
  const bridge = native();
  const ranges: string[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    ranges.push(new Headers(init.headers).get("Range")!);
    if (ranges.length === 2) throw new TypeError("lost");
    const first = ranges.length === 1;
    if (!first) expect(new URL(url).searchParams.get("downloadVersion")).toBe('"v1"');
    return new Response(first ? "a" : "b", {
      status: 206,
      headers: { "Content-Range": first ? "bytes 0-0/2" : "bytes 1-1/2", ETag: '"v1"' },
    });
  });
  await downloadFile({ ...params, size: 9000000 });
  expect(ranges).toHaveLength(3);
  expect(ranges[1]).toBe(ranges[2]);
  expect(bridge.download).not.toHaveBeenCalled();
  expect(bridge.saveBase64).toHaveBeenCalledOnce();
});
it("fails over to the configured relay on a stalled read", async () => {
  vi.useFakeTimers();
  native();
  syncRoutes([{ id: "n", url: "https://node.test", relayUrl: "https://relay.test/n" } as any]);
  const urls: string[] = [];
  vi.stubGlobal("fetch", (url: string, { signal }: RequestInit) => {
    urls.push(url);
    if (url.startsWith("https://relay.test")) return Promise.resolve(new Response("a"));
    return new Promise((_resolve, reject) => signal?.addEventListener("abort", () => reject(signal.reason)));
  });
  const result = downloadFile(params);
  await vi.advanceTimersByTimeAsync(32000);
  await result;
  expect(urls[1]).toMatch(/^https:\/\/relay.test\/n\/api\/file/);
});
it("rejects changed versions before saving", async () => {
  const bridge = native();
  let n = 0;
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response("a", {
        status: 206,
        headers: { "Content-Range": "bytes " + n + "-" + n + "/2", ETag: String(n++) },
      }),
  );
  await expect(downloadFile(params)).rejects.toThrow();
  expect(bridge.saveBase64).not.toHaveBeenCalled();
});
it("does not restart a download after a local save error", async () => {
  const bridge = native();
  bridge.saveBase64.mockReturnValue("disk full");
  const fetch = vi.fn(async () => new Response("a"));
  vi.stubGlobal("fetch", fetch);
  await expect(downloadFile(params)).rejects.toThrow("disk full");
  expect(fetch).toHaveBeenCalledOnce();
});
it("hands a local blob to browser downloads", async () => {
  const a = { click: vi.fn(), remove: vi.fn(), style: {}, href: "" };
  vi.stubGlobal("window", { location: { protocol: "https:" } });
  vi.stubGlobal("document", { createElement: () => a, body: { appendChild: vi.fn() } });
  vi.stubGlobal("fetch", async () => new Response("a"));
  await downloadFile(params);
  expect(a.href).toMatch(/^blob:/);
  expect(a.click).toHaveBeenCalledOnce();
});
it("reports an unreadable local slice before sending data", async () => {
  const bad = new File(["x"], "bad.mp4");
  bad.slice = () =>
    ({
      size: 1,
      stream() {
        throw new Error("read failed");
      },
    }) as Blob;
  const stages: string[] = [];
  vi.stubGlobal("fetch", async (url: string) => {
    stages.push(new URL(url).searchParams.get("stage")!);
    return Response.json({ offset: 0 });
  });
  await expect(uploadFiles({ ...params, files: [bad] })).rejects.toThrow("action.uploadReadFailed");
  expect(stages).toEqual(["start", "cancel"]);
});
it("never reports completion after a short acknowledgement", async () => {
  const progress: number[] = [];
  vi.stubGlobal("fetch", async () => Response.json({ offset: 0 }));
  await expect(
    uploadFiles({ ...params, files: [file], onProgress: (p) => progress.push(p.percent) }),
  ).rejects.toThrow();
  expect(progress).not.toContain(100);
});
it("does not silently save a truncated response", async () => {
  const bridge = native();
  vi.stubGlobal("fetch", async () => new Response("a", { headers: { "Content-Length": "2" } }));
  await expect(downloadFile(params)).rejects.toThrow();
  expect(bridge.saveBase64).not.toHaveBeenCalled();
});
it("supports an empty file", async () => {
  const bridge = native();
  vi.stubGlobal("fetch", async () => new Response("", { headers: { "Content-Length": "0" } }));
  await downloadFile({ ...params, size: 0 });
  expect(bridge.saveBase64).toHaveBeenCalledOnce();
});
