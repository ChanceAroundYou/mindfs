import React, { useState } from "react";
import { isDirectImageSrc, resolveMarkdownHref } from "../common/markdownUtils";
import { protectedBlobNode, useProtectedBlobUrl } from "../../hooks/useProtectedBlobUrl";
import { ImageZoomOverlay } from "../common/ImageZoomOverlay";
import { useI18n } from "../../i18n/index";

// Virtual rows can remount before the protected URL is ready. Keep dimensions,
// never blob URLs or image bytes, so the previous layout survives that gap.
const imageSizes = new Map<string, { width: number; height: number }>();

export function MarkdownImage({
  src = "",
  alt = "",
  title,
  width,
  currentPath = "",
  root,
}: {
  src?: string;
  alt?: string;
  title?: string;
  width?: number | string;
  currentPath?: string;
  root?: string;
}) {
  const { t } = useI18n();
  const [zoomed, setZoomed] = useState(false);
  const trimmedSrc = src.trim();
  const directSrc = isDirectImageSrc(trimmedSrc);
  const resolvedPath = trimmedSrc && root && !directSrc
    ? resolveMarkdownHref(currentPath, trimmedSrc)
    : "";
  const nodeId = root && resolvedPath ? protectedBlobNode(root) : undefined;
  const protectedSrc = useProtectedBlobUrl(
    root && resolvedPath ? { rootId: root, path: resolvedPath, nodeId } : undefined,
  );
  const resolvedSrc = directSrc
    ? trimmedSrc
    : !root
      ? trimmedSrc
      : resolvedPath
        ? protectedSrc
        : "";

  const key = resolvedPath ? JSON.stringify([nodeId, root, resolvedPath]) : "";
  const size = key && imageSizes.get(key);
  const reserved: React.CSSProperties = size ? {
    width: width ?? size.width, maxWidth: "100%", aspectRatio: `auto ${size.width}/${size.height}`,
  } : {};

  if (!resolvedSrc) {
    return (
      <span
        style={{
          ...reserved,
          display: size ? "block" : "inline-block",
          ...(size ? { margin: "1em 0", overflow: "hidden" } : {}),
          color: "var(--text-secondary)",
          fontSize: size ? "inherit" : "13px",
        }}
      >
        {alt || title || src}
      </span>
    );
  }

  return (
    <>
      <img
        src={resolvedSrc}
        alt={alt}
        title={title || t("imageViewer.expand")}
        width={width ?? (size ? size.width : undefined)}
        style={{ aspectRatio: reserved.aspectRatio, cursor: "zoom-in" }}
        height={size ? size.height : undefined}
        onLoad={({ currentTarget: img }) => {
          if (!key || !img.naturalWidth || !img.naturalHeight) return;
          imageSizes.delete(key);
          imageSizes.set(key, { width: img.naturalWidth, height: img.naturalHeight });
          if (imageSizes.size > 256) imageSizes.delete(imageSizes.keys().next().value!);
        }}
        onClick={(event) => {
          // 图片可能被包在链接里（[![img](a)](b)）：点图是「我要看大图」，
          // 不该顺带跳走，所以把这次点击从链接上摘下来。
          event.preventDefault();
          event.stopPropagation();
          setZoomed(true);
        }}
      />
      {zoomed && (
        <ImageZoomOverlay src={resolvedSrc} alt={alt || title || ""} onClose={() => setZoomed(false)} />
      )}
    </>
  );
}
