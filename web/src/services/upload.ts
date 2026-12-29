import { fileTransfer, PART_SIZE } from "./net/fileTransfer";
import { translateNow } from "../i18n/index";
import { appURL } from "./net/base";
import { getRootNodeId } from "./net/rootNode";
import type { UploadProgress } from "../shared/uploadTypes";

export type { UploadProgress } from "../shared/uploadTypes";

export type UploadedFile = {
  path: string;
  agent_path?: string;
  name: string;
  mime: string;
  size: number;
};

type UploadResponse = {
  files?: UploadedFile[];
};

export async function uploadFiles(params: {
  rootId: string;
  files: File[];
  dir?: string;
  onProgress?: (progress: UploadProgress) => void;
  signal?: AbortSignal;
  nodeId?: string;
}): Promise<UploadedFile[]> {
  const { rootId, files, signal, onProgress } = params;
  const node = params.nodeId || getRootNodeId(rootId);
  const transfer = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
    byte.toString(16).padStart(2, "0"),
  ).join("");
  const request = fileTransfer(signal);
  // 固定本批文件的节点和账户。切换会话不能把后续块送到另一处。
  const base = appURL("/api/upload", new URLSearchParams({ root: rootId, transfer }), node);
  const url = (stage: string, offset = 0) => base + "&stage=" + stage + "&offset=" + offset;
  const post = <T>(stage: string, body?: BodyInit, offset?: number) =>
    request<T>(url(stage, offset), { method: "POST", body }, async (res) => {
      try {
        return await res.json();
      } catch {
        throw new TypeError("Incomplete acknowledgement");
      }
    });
  const total = files.reduce((sum, f) => sum + f.size, 0);
  const start = performance.now();
  let loaded = 0;
  const report = (percent: number) =>
    onProgress?.({
      loaded,
      total,
      percent,
      speedBps: (loaded * 1000) / Math.max(1, performance.now() - start),
    });

  const manifest = files.map(({ name, type, size }) => ({ name, type, size }));
  report(0);
  const ack = await post<{ offset: number }>("start", JSON.stringify({ dir: params.dir, files: manifest }));
  if (ack.offset !== 0) throw new Error(translateNow("action.uploadFailed"));
  let finishing = false;
  try {
    for (const file of files) {
      for (let pos = 0; pos < file.size; pos += PART_SIZE) {
        const slice = file.slice(pos, pos + PART_SIZE);
        const part = await readPart(slice, signal);
        const next = await post<{ offset: number }>("part", part, loaded);
        if (next.offset !== loaded + part.size) throw new Error(translateNow("action.uploadFailed"));
        loaded = next.offset;
        report(Math.min(99, Math.floor((100 * loaded) / total)));
      }
    }
    finishing = true;
    const result = await post<UploadResponse>("finish");
    if (
      !Array.isArray(result.files) ||
      result.files.length !== files.length ||
      result.files.some((f, i) => !f.path || f.size !== files[i].size)
    ) {
      throw new Error(translateNow("action.uploadFailed"));
    }
    report(100);
    return result.files;
  } catch (err) {
    if (!finishing) {
      void fetch(url("cancel"), { method: "POST", signal: AbortSignal.timeout(5000) }).catch(() => {});
    }
    throw err;
  }
}

async function readPart(slice: Blob, signal?: AbortSignal): Promise<Blob> {
  const controller = new AbortController();
  const cancel = () => controller.abort();
  if (signal?.aborted) throw new DOMException("Cancelled", "AbortError");
  signal?.addEventListener("abort", cancel, { once: true });
  const timer = setTimeout(cancel, 30000);
  try {
    const stream = slice.stream().pipeThrough(new TransformStream(), { signal: controller.signal });
    const copy = await new Response(stream).blob();
    if (copy.size !== slice.size) throw new Error("Incomplete part");
    return copy;
  } catch {
    if (signal?.aborted) throw new DOMException("Cancelled", "AbortError");
    throw new Error(translateNow("action.uploadReadFailed"));
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", cancel);
  }
}

export function isUploadAbortError(error: unknown): boolean {
  return error instanceof Error && error.name === "AbortError";
}

/**
 * 消息正文里引用一个上传文件的 **token 组装点**。
 *
 * 这个形状此前在 4 个文件里各写了一遍（`App.tsx` 富文本发送、`TaskDetailPanel` 任务编辑、
 * `ActionBar` 聊天发送、`tokenEditorUtils` 编辑器序列化）—— 改一处必漏三处（冲突⑮a）。
 * 收敛到一处之后，扫描 `` `[file: ${ `` 只应命本函数。
 */
export function formatFileToken(path: string): string {
  return `[file: ${path}]`;
}

/** 取一个上传文件用于 token 的路径：agent 侧路径优先（见 `UploadedFile.agent_path`）。 */
export function fileTokenPath(file: { agent_path?: string; path?: string } | null | undefined): string {
  return String(file?.agent_path || file?.path || "").trim();
}
