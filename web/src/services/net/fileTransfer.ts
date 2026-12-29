import { transferRoutes } from "./nodeFailover";
import { translateNow } from "../../i18n/index";

export const PART_SIZE = 768 * 1024;
const TIMEOUT = 30000;

function checkAbort(signal?: AbortSignal) {
  if (signal?.aborted) throw new DOMException("Cancelled", "AbortError");
}

// Deadline covers the body as well as headers. Only bounded, replayable requests
// use this transport. A failing route never changes other sessions' routing.
export function fileTransfer(signal?: AbortSignal) {
  let preferred = 0;
  return async function request<T>(
    url: string,
    init: RequestInit,
    consume: (response: Response) => Promise<T>,
  ): Promise<T> {
    const routes = transferRoutes(url);
    for (let attempt = 0; ; attempt++) {
      checkAbort(signal);
      const controller = new AbortController();
      const cancel = () => controller.abort();
      signal?.addEventListener("abort", cancel, { once: true });
      const timer = setTimeout(cancel, TIMEOUT);
      try {
        const res = await fetch(routes[preferred % routes.length], {
          ...init,
          signal: controller.signal,
          cache: "no-store",
        });
        if ([408, 502, 503, 504, 520, 521, 522, 523, 524, 525, 526, 530].includes(res.status)) {
          throw new TypeError("HTTP " + res.status);
        }
        if (!res.ok) {
          const reason = (await res.text()).slice(0, 240);
          let detail = reason;
          try {
            detail = JSON.parse(reason).error || reason;
          } catch {
            /* plain text */
          }
          throw new Error("HTTP " + res.status + " " + detail);
        }
        return await consume(res);
      } catch (err) {
        checkAbort(signal);
        if (!(err instanceof TypeError) && !controller.signal.aborted) throw err;
        if (attempt >= 2) {
          throw new Error(
            translateNow("transfer.interrupted") +
              " (" +
              (controller.signal.aborted ? "timeout" : (err as Error).message) +
              ")",
          );
        }
        preferred = (preferred + 1) % routes.length;
      } finally {
        clearTimeout(timer);
        signal?.removeEventListener("abort", cancel);
        controller.abort();
      }
      await new Promise((resolve) => setTimeout(resolve, 250 * (attempt + 1)));
    }
  };
}

export async function readDownload(url: string, signal?: AbortSignal): Promise<Blob> {
  const request = fileTransfer(signal);
  const parts: Blob[] = [];
  let offset = 0;
  let size = 0;
  let version = "";
  do {
    const target = new URL(url);
    if (version) target.searchParams.set("downloadVersion", version);
    const headers = { Range: "bytes=" + offset + "-" + (offset + PART_SIZE - 1) };
    const part: { blob: Blob; size: number; version: string } = await request(
      target.href,
      { headers },
      async (response) => {
        const blob = await response.blob();
        // An older server may answer the initial Range with the full file.
        if (response.status === 200 && !offset) {
          const length = response.headers.get("Content-Length");
          if (length && !response.headers.has("Content-Encoding") && Number(length) !== blob.size) {
            throw new TypeError("Incomplete file");
          }
          return { blob, size: blob.size, version: "" };
        }
        const range = /^bytes (\d+)-(\d+)\/(\d+)$/.exec(response.headers.get("Content-Range") || "");
        const tag = response.headers.get("ETag");
        if (
          response.status !== 206 ||
          !range ||
          !tag ||
          Number(range[1]) !== offset ||
          Number(range[2]) >= Number(range[3]) ||
          (offset && (version !== tag || size !== Number(range[3])))
        ) {
          throw new Error(translateNow("download.readFailed"));
        }
        if (!blob.size || blob.size !== Number(range[2]) - offset + 1)
          throw new TypeError("Incomplete range");
        return { blob, size: Number(range[3]), version: tag };
      },
    );
    parts.push(part.blob);
    offset += part.blob.size;
    size = part.size;
    version = part.version;
  } while (offset < size);
  return new Blob(parts, { type: parts[0].type });
}
