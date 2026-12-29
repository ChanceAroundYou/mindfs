import { afterEach, expect, it, vi } from "vitest";
import { uploadFiles } from "../src/services/upload";
import { downloadFile } from "../src/services/platform/download";

const platform = vi.hoisted(() => vi.fn(() => true));
vi.mock("../src/services/platform/runtime", () => ({
  isAndroidRuntime: platform, isNativeShellRuntime: platform,
  supportsCustomNativePlugins: () => true,
}));
vi.mock("../src/services/net/base", () => ({ appURL: (path: string) => "https://node.test" + path }));
vi.mock("../src/i18n/index", () => ({ translateNow: (key: string) => key }));
afterEach(() => { platform.mockReturnValue(true); vi.unstubAllGlobals(); vi.useRealTimers(); });

function captureUpload() {
  const send = vi.fn();
  vi.stubGlobal("XMLHttpRequest", class {
    upload = {};
    open() {}
    send(data: FormData) {
      send(data);
      Object.assign(this, {status: 200, responseText: '{"files":[]}', getAllResponseHeaders: () => ""});
      (this as any).onload();
    }
  });
  return send;
}
it("copies picker bytes before sending one multipart request", async () => {
  const send = captureUpload();
  const file = new File(["video"], "clip.mp4", {type: "video/mp4"});
  await uploadFiles({rootId: "r", nodeId: "n", files: [file], dir: "folder"});
  expect(send).toHaveBeenCalledTimes(1);
  const form = send.mock.calls[0][0];
  const part = form.get("files");
  expect(part).not.toBe(file);
  expect([part.name, part.type, await part.text(), form.get("dir")]).toEqual(["clip.mp4", "video/mp4", "video", "folder"]);
});
it("does not post unreadable picker files", async () => {
  const send = captureUpload();
  const file = new File(["x"], "clip.mp4");
  file.stream = () => { throw new Error("read"); };
  await expect(uploadFiles({rootId:"r", nodeId:"n", files:[file]})).rejects.toThrow("action.uploadReadFailed");
  expect(send).not.toHaveBeenCalled();
});
function android() {
  const bridge = { download: vi.fn(() => ""), saveBase64: vi.fn(() => "") };
  vi.stubGlobal("window", {MindFSNativeDownload: bridge});
  vi.stubGlobal("document", {});
  vi.stubGlobal("FileReader", class {
    result = "data:text/plain;base64,YQ==";
    readAsDataURL() { (this as any).onload(); }
  });
  return bridge;
}
const params = {rootId:"r", nodeId:"n", path:"a.txt"};
it("saves a small download through the active webview", async () => {
  const bridge = android();
  vi.stubGlobal("fetch", vi.fn(async () => new Response("a", {headers: {"Content-Length":"1","Content-Type":"text/plain"}})));
  expect((await downloadFile(params)).savedLabelKey).toBe("fileViewer.downloadSavedNative");
  expect(bridge.saveBase64).toHaveBeenCalledWith("YQ==","a.txt","text/plain");
  expect(bridge.download).not.toHaveBeenCalled();
});
it("reports queued rather than saved for large downloads", async () => {
  const bridge = android();
  vi.stubGlobal("fetch", vi.fn(async () => new Response("a", {headers: {"Content-Length":"999999999"}})));
  expect((await downloadFile(params)).savedLabelKey).toBe("download.queued");
  expect(bridge.download).toHaveBeenCalledOnce();
  expect(bridge.saveBase64).not.toHaveBeenCalled();
});
it("cancels an in-flight picker read before posting", async () => {
  const send = captureUpload();
  const controller = new AbortController();
  const file = new File(["x"], "clip.mp4");
  file.stream = () => new ReadableStream();
  const pending = uploadFiles({...params, files:[file], signal: controller.signal});
  controller.abort();
  await expect(pending).rejects.toMatchObject({name: "AbortError"});
  expect(send).not.toHaveBeenCalled();
});
it("does not open a second connection for a known large file", async () => {
  const bridge = android();
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  await downloadFile({...params, size: 9000000});
  expect(fetch).not.toHaveBeenCalled();
  expect(bridge.download).toHaveBeenCalledOnce();
});
it("ends a stalled read and tries the system queue once", async () => {
  vi.useFakeTimers();
  const bridge = android();
  vi.stubGlobal("fetch", (_url: string, {signal}: RequestInit) => new Promise((_resolve, reject) => {
    signal?.addEventListener("abort", () => reject(signal.reason));
  }));
  const result = downloadFile(params);
  await vi.advanceTimersByTimeAsync(30000);
  expect((await result).savedLabelKey).toBe("download.queued");
  expect(bridge.download).toHaveBeenCalledOnce();
});
it("reports a failed save without starting another download", async () => {
  const bridge = android();
  bridge.saveBase64.mockReturnValue("disk full");
  vi.stubGlobal("fetch", async () => new Response("a"));
  await expect(downloadFile(params)).rejects.toThrow("disk full");
  expect(bridge.download).not.toHaveBeenCalled();
});
it("keeps HTTP errors out of the system download queue", async () => {
  const bridge = android();
  vi.stubGlobal("fetch", async () => new Response("", {status:404}));
  await expect(downloadFile(params)).rejects.toThrow("404");
  expect(bridge.download).not.toHaveBeenCalled();
});
it("uses the Android bridge on a remote page without Capacitor platform flags", async () => {
  platform.mockReturnValue(false);
  const bridge = android();
  const send = captureUpload();
  const file = new File(["video"], "clip.mp4");
  await uploadFiles({...params, files: [file]});
  expect(send.mock.calls[0][0].get("files")).not.toBe(file);
  vi.stubGlobal("fetch", async () => new Response("a"));
  await downloadFile({...params, path: "LICENSE", size: 34523});
  expect(bridge.saveBase64).toHaveBeenCalledWith("YQ==", "LICENSE", "text/plain;charset=utf-8");
  await downloadFile({...params, size: 9000000});
  expect(bridge.download).toHaveBeenCalledOnce();
});
