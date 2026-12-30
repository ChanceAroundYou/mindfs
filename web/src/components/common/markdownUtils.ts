export function normalizePosixPath(input: string): string {
  const absolute = input.startsWith("/");
  const parts = input.split("/").filter((part) => part && part !== ".");
  const normalized: string[] = [];
  for (const part of parts) {
    if (part === "..") {
      normalized.pop();
      continue;
    }
    normalized.push(part);
  }
  return absolute ? `/${normalized.join("/")}` : normalized.join("/");
}

export function dirnamePosix(input: string): string {
  const normalized = normalizePosixPath(input.replace(/\\/g, "/"));
  if (!normalized || !normalized.includes("/")) return ".";
  const parts = normalized.split("/");
  parts.pop();
  return parts.join("/") || ".";
}

export function resolveMarkdownHref(currentPath: string, href: string): string {
  const trimmed = href.trim()
    .replace(/#L(\d+)(?:C(\d+))?-L?\d+(?:C\d+)?$/i, (_, line, column) =>
      column ? "#L" + line + "C" + column : "#L" + line)
    .replace(/:(\d+):(\d+)$/, "#L$1C$2");
  if (!trimmed) return "";
  if (trimmed.startsWith("file://")) {
    return decodeURIComponent(trimmed.slice("file://".length));
  }
  if (trimmed.startsWith("/")) {
    return decodeURIComponent(trimmed);
  }
  const baseDir = currentPath ? dirnamePosix(currentPath) : ".";
  return decodeURIComponent(normalizePosixPath(`${baseDir}/${trimmed}`));
}

export function isExternalHref(href: string): boolean {
  return /^(https?:|mailto:|tel:)/i.test(href);
}

export function isDirectImageSrc(src: string): boolean {
  return /^(https?:|data:|blob:)/i.test(src);
}

type MathDollar = { line: number; col: number };

/**
 * 找出 fenced code 之外所有 `$$` 的位置。行内代码 span 用等长空白掩掉，
 * 避免把 `` `$$` `` 这种示例当成真定界符。转义的 `\$$` 也不算。
 */
function findDollarMathDelimiters(lines: string[]): MathDollar[] {
  const tokens: MathDollar[] = [];
  let fenced = false;
  let fenceMarker = "";

  lines.forEach((line, lineIndex) => {
    const fenceMatch = /^(\s*)(`{3,}|~{3,})/.exec(line);
    if (fenceMatch) {
      const marker = fenceMatch[2][0];
      if (!fenced) {
        fenced = true;
        fenceMarker = marker;
      } else if (marker === fenceMarker) {
        fenced = false;
        fenceMarker = "";
      }
      return;
    }
    if (fenced) return;

    const masked = line.replace(/(`+)[^`]*?\1/g, (match) => " ".repeat(match.length));
    for (let col = masked.indexOf("$$"); col !== -1; col = masked.indexOf("$$", col + 2)) {
      let backslashes = 0;
      for (let back = col - 1; back >= 0 && line[back] === "\\"; back -= 1) backslashes += 1;
      if (backslashes % 2 === 1) continue;
      tokens.push({ line: lineIndex, col });
    }
  });

  return tokens;
}

/**
 * remark-math 的 flow math 只在 `$$` 独占整行时闭合：行首 `$$内容` 会把同一行
 * 剩下的内容当作 meta 丢掉，而 `内容$$` 结尾的定界符又闭不上，于是一条消息里
 * 一个 `$$` 能把后面整篇 markdown 全吞进同一个公式节点（KaTeX 报错 → 整段红字）。
 *
 * 这里只规范「行首 `$$` 且跨行的配对」：把开/闭 `$$` 各挪到独占一行，
 * 同一行内的 `$$x$$` 与行中的 `$$` 保持原样（remark-math 按 inlineMath 处理，正常）。
 */
function normalizeDisplayMathDelimiters(content: string): string {
  const lines = content.split("\n");
  const tokens = findDollarMathDelimiters(lines);
  if (tokens.length < 2) return content;

  const edits = new Map<number, { at: number; text: string }[]>();
  const insert = (line: number, at: number, text: string) => {
    const list = edits.get(line);
    if (list) list.push({ at, text });
    else edits.set(line, [{ at, text }]);
  };

  for (let i = 0; i + 1 < tokens.length; i += 2) {
    const open = tokens[i];
    const close = tokens[i + 1];
    if (open.line === close.line) continue;

    const openLine = lines[open.line];
    if (openLine.slice(0, open.col).trim() !== "") continue;
    if (openLine.slice(open.col + 2).trim() !== "") {
      insert(open.line, open.col + 2, "\n");
    }

    const closeLine = lines[close.line];
    if (closeLine.slice(0, close.col).trim() !== "") {
      insert(close.line, close.col, "\n");
    }
    if (closeLine.slice(close.col + 2).trim() !== "") {
      insert(close.line, close.col + 2, "\n");
    }
  }

  if (edits.size === 0) return content;

  return lines
    .map((line, index) => {
      const list = edits.get(index);
      if (!list) return line;
      return [...list]
        .sort((a, b) => b.at - a.at)
        .reduce((result, edit) => result.slice(0, edit.at) + edit.text + result.slice(edit.at), line);
    })
    .join("\n");
}

export function normalizeMarkdownMathDelimiters(content: string): string {
  const lines = content.split("\n");
  let fenced = false;
  let fenceMarker = "";

  const rewritten = lines
    .map((line) => {
      const fenceMatch = /^(\s*)(`{3,}|~{3,})/.exec(line);
      if (fenceMatch) {
        const marker = fenceMatch[2][0];
        if (!fenced) {
          fenced = true;
          fenceMarker = marker;
        } else if (marker === fenceMarker) {
          fenced = false;
          fenceMarker = "";
        }
        return line;
      }

      if (fenced) return line;

      const trimmed = line.trim();
      if (trimmed === "\\[" || trimmed === "\\]") {
        return `${line.slice(0, line.indexOf(trimmed))}$$`;
      }

      return line.replace(/\\\((.+?)\\\)/g, (_match, formula: string) => `$${formula}$`);
    })
    .join("\n");

  return normalizeDisplayMathDelimiters(rewritten);
}

type HastNode = {
  type: string;
  tagName?: string;
  properties?: Record<string, unknown>;
  children?: HastNode[];
  value?: string;
};

function collectHastText(node: HastNode): string {
  if (typeof node.value === "string") return node.value;
  return (node.children || []).map(collectHastText).join("");
}

function isKatexErrorNode(node: HastNode): boolean {
  if (node.type !== "element" || node.tagName !== "span") return false;
  const className = node.properties?.className;
  return Array.isArray(className) && className.includes("katex-error");
}

/**
 * rehype-katex 渲染失败时会把公式原文整段放进 `.katex-error` 并内联
 * `color:#cc0000`；定界符错位把正文吞进公式节点时，整片文字都会变成红色。
 * 这里保留一个小号红色错误标记，原文按正文颜色输出，保持可读。
 */
export function rehypeKatexErrorsReadable() {
  return function transform(tree: HastNode) {
    const visit = (node: HastNode) => {
      if (!node.children) return;
      node.children = node.children.map((child) => {
        if (isKatexErrorNode(child)) {
          const title = typeof child.properties?.title === "string" ? child.properties.title : "";
          const readable: HastNode = {
            type: "element",
            tagName: "span",
            properties: {
              className: ["katex-error-readable"],
              ...(title ? { title } : {}),
            },
            children: [
              {
                type: "element",
                tagName: "span",
                properties: { className: ["katex-error-badge"] },
                children: [{ type: "text", value: "公式错误" }],
              },
              {
                type: "element",
                tagName: "span",
                properties: { className: ["katex-error-source"] },
                children: [{ type: "text", value: collectHastText(child) }],
              },
            ],
          };
          return readable;
        }
        visit(child);
        return child;
      });
    };
    visit(tree);
  };
}
