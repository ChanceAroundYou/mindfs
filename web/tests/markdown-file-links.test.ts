import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test, vi } from "vitest";
import { useMarkdownViewer } from "../src/hooks/useMarkdownViewer";

vi.mock("prismjs/components/prism-javascript", () => ({}));
vi.mock("prismjs/components/prism-typescript", () => ({}));
vi.mock("prismjs/components/prism-jsx", () => ({}));
vi.mock("prismjs/components/prism-tsx", () => ({}));
vi.mock("prismjs/components/prism-bash", () => ({}));
vi.mock("prismjs/components/prism-json", () => ({}));
vi.mock("prismjs/components/prism-diff", () => ({}));
vi.mock("../src/components/common/MarkdownCodeBlocks", () => ({}));
vi.mock("../src/components/common/MarkdownImage", () => ({}));
vi.mock("../src/services/platform/platformNavigation", () => ({}));

function render(content: string, clickable = true) {
  function Viewer() {
    return useMarkdownViewer({ content, onFileClick: clickable ? vi.fn() : undefined }).viewer;
  }
  return renderToStaticMarkup(createElement(Viewer));
}

test("agy file links reach the internal file handler", () => {
  expect(render("[代码](file:///home/me/AIS/a%20b.py#L32-L38)")).toContain('href="#"');
  expect(render("[代码](file:///home/me/AIS/a.py:32:4)")).toContain('href="#"');
});

test("file links cannot navigate the browser or enable unsafe protocols", () => {
  expect(render("[a](file:///home/me/a.py)", false)).not.toContain("/home/me");
  for (const href of ["file:///home/%ZZ", "file:///home/%2E%2E/a", "file://host/share", "file:////host/share", "javascript:alert(1)"]) {
    expect(render(`[a](${href})`)).not.toContain('href="#"');
  }
  expect(render("[web](https://example.org)")).toContain('href="https://example.org"');
});

test("agy locations resolve against the session project at the first selected line", async () => {
  const { resolveMarkdownHref } = await import("../src/components/common/markdownUtils");
  const { parseFileLocation } = await import("../src/app/appPath");
  const { normalizePathForRoot } = await import("../src/services/fileNavigation");
  for (const suffix of ["#L32-L38", ":32:4", "#L32", ":32"]) {
    const location = parseFileLocation(resolveMarkdownHref("", "/home/me/AIS/a%20b.py" + suffix));
    expect(normalizePathForRoot(location.path, "/home/me/AIS")).toBe("a b.py");
    expect(location.targetLine).toBe(32);
    if (suffix === ":32:4") expect(location.targetColumn).toBe(4);
  }
});
