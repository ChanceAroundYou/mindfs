import type { Root } from "hast";
import { visit } from "unist-util-visit";

// Convert agy local file links before sanitization. Never allow file: in browser URLs.
export function rehypeFileLinks() {
  return (tree: Root) => {
    visit(tree, "element", (node) => {
      if (node.tagName !== "a") return;
      const href = node.properties.href;
      if (typeof href !== "string") return;
      const match = /^file:\/\/(?:localhost)?(\/[^/\\].*)$/i.exec(href);
      if (!match) return;
      try {
        const path = decodeURIComponent(match[1]);
        if (/^\/[/\\]|[\x00-\x1f]|(?:^|[/\\])\.\.(?:[/\\]|$)/.test(path)) return;
        node.properties.href = match[1];
      } catch {
        // Leave malformed URIs to the default sanitizer.
      }
    });
  };
}
