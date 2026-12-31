export function fullFilePath(rootPath: string | undefined, path: string): string {
  const base = String(rootPath || "").trim();
  const relative = String(path || "").trim();
  if (!base || /^(?:[\\/]|[A-Za-z]:[\\/])/.test(relative)) return relative;

  const separator = base.includes("\\") ? "\\" : "/";
  const normalizedBase = base.replace(/[\\/]+$/, "");
  const normalizedRelative = relative.replace(/^[\\/]+/, "").replace(/[\\/]/g, separator);
  return normalizedRelative ? `${normalizedBase}${separator}${normalizedRelative}` : normalizedBase;
}
