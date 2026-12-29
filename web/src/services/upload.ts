import { isAndroidRuntime } from "./platform/runtime";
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
  params.nodeId = params.nodeId || getRootNodeId(params.rootId);
  const formData = new FormData();
  // 远程页面可能只有 MainActivity 注册的 Java 接口，没有 Capacitor 平台标记。
  const androidPicker = isAndroidRuntime() ||
    (typeof window !== "undefined" && "MindFSNativeDownload" in window);
  for (const file of params.files) {
    if (params.signal?.aborted) throw uploadAbortError();
    if (androidPicker && file.size > 0) {
      formData.append("files", await snapshotPickerFile(file, params.signal), file.name);
    } else {
      formData.append("files", file);
    }
  }
  if (params.dir) {
    formData.append("dir", params.dir);
  }

  const query = new URLSearchParams({ root: params.rootId });
  const requestURL = appURL("/api/upload", query, params.nodeId);
  const response = await uploadFormData(requestURL, formData, params.onProgress, params.signal);
  if (!response.ok) {
    let message = `Upload failed: ${response.status}`;
    try {
      const payload = (await response.json()) as { error?: string };
      if (payload?.error) {
        message = payload.error;
      }
    } catch {
    }
    throw new Error(message);
  }
  const payload = (await response.json()) as UploadResponse;
  return Array.isArray(payload.files) ? payload.files : [];
}

export function isUploadAbortError(error: unknown): boolean {
  return error instanceof Error && error.name === "AbortError";
}

// Android 的相册文件可能由临时 content URI 支撑。先顺序读成独立 Blob，
// 避免 XHR 发送 multipart 时再次打开原文件，也不在 JS 堆里保留整个视频。
async function snapshotPickerFile(file: File, signal?: AbortSignal): Promise<Blob> {
  try {
    const stream = file.stream().pipeThrough(new TransformStream(), { signal });
    const copy = await new Response(stream, { headers: { "Content-Type": file.type } }).blob();
    if (copy.size !== file.size) throw new Error("Incomplete file");
    return copy;
  } catch {
    if (signal?.aborted) throw uploadAbortError();
    throw new Error(translateNow("action.uploadReadFailed"));
  }
}

function uploadFormData(
  requestURL: string,
  formData: FormData,
  onProgress?: (progress: UploadProgress) => void,
  signal?: AbortSignal,
): Promise<Response> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(uploadAbortError());
      return;
    }
    const xhr = new XMLHttpRequest();
    const startTime = performance.now();
    let lastLoaded = 0;
    let lastTime = startTime;
    let lastSpeedBps = 0;
    xhr.open("POST", requestURL, true);
    xhr.upload.onprogress = (event) => {
      if (!event.lengthComputable || event.total <= 0) {
        return;
      }
      const now = performance.now();
      const elapsedSeconds = Math.max((now - lastTime) / 1000, 0.001);
      lastSpeedBps = Math.max(0, (event.loaded - lastLoaded) / elapsedSeconds);
      lastLoaded = event.loaded;
      lastTime = now;
      onProgress?.({
        loaded: event.loaded,
        total: event.total,
        speedBps: lastSpeedBps,
        percent: Math.min(100, Math.max(0, Math.round((event.loaded / event.total) * 100))),
      });
    };
    const cleanup = () => {
      signal?.removeEventListener("abort", handleAbort);
    };
    const handleAbort = () => {
      xhr.abort();
    };
    signal?.addEventListener("abort", handleAbort, { once: true });
    xhr.onerror = () => {
      cleanup();
      reject(new Error("Upload failed: network error"));
    };
    xhr.ontimeout = () => {
      cleanup();
      reject(new Error("Upload failed: timeout"));
    };
    xhr.onabort = () => {
      cleanup();
      reject(uploadAbortError());
    };
    xhr.onload = () => {
      cleanup();
      onProgress?.({ loaded: 1, total: 1, percent: 100, speedBps: lastSpeedBps });
      resolve(new Response(xhr.responseText, {
        status: xhr.status,
        statusText: xhr.statusText,
        headers: parseXHRHeaders(xhr.getAllResponseHeaders()),
      }));
    };
    xhr.send(formData);
  });
}

function parseXHRHeaders(rawHeaders: string): Headers {
  const headers = new Headers();
  rawHeaders.trim().split(/[\r\n]+/).forEach((line) => {
    const index = line.indexOf(":");
    if (index <= 0) {
      return;
    }
    headers.append(line.slice(0, index).trim(), line.slice(index + 1).trim());
  });
  return headers;
}

function uploadAbortError(): Error {
  const error = new Error("Upload aborted");
  error.name = "AbortError";
  return error;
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
