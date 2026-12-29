// Compare structural copies across files. Run from web; use an exported src tree for history.
import ts from "typescript";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const root = process.argv[2] || "src";
const counts = { files: 0, lines: 0 };
const limits = { functions: 240, styles: 180, paths: 32 };
const groups = { functions: new Map(), styles: new Map(), paths: new Map() };
const tags = new Set(["button","Button","IconButton","svg","Select","select","input","textarea"]);
function record(map, node, file) {
  const key = node.getText().replace(/\s+/g, " ");
  const locations = map.get(key) || [];
  locations.push(file);
  map.set(key, locations);
}
for (const file of readdirSync(root, { recursive: true }).sort()) {
  if (!/\.tsx?$/.test(file)) continue;
  const source = readFileSync(join(root, file), "utf8");
  counts.files++;
  counts.lines += source.split("\n").length - 1;
  function walk(node) {
    if (ts.isFunctionLike(node) && node.body) record(groups.functions, node.body, file);
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const name = node.tagName.getText();
      if (tags.has(name)) counts[name] = (counts[name] || 0) + 1;
    }
    if (ts.isJsxAttribute(node)) {
      const name = node.name.getText();
      const value = node.initializer;
      if (name === "style" && value?.expression && ts.isObjectLiteralExpression(value.expression))
        record(groups.styles, value.expression, file);
      if (name === "d" && value && ts.isStringLiteral(value)) record(groups.paths, value, file);
    }
    ts.forEachChild(node, walk);
  }
  walk(ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true));
}
console.log(counts);
for (const [kind, map] of Object.entries(groups)) {
  const duplicates = [...map].filter(([key, files]) =>
    new Set(files).size > 1 && (kind !== "functions" || key.length >= limits.functions));
  console.log(kind, "cross-file groups", duplicates.length);
  for (const [key, files] of duplicates) {
    if (key.length < limits[kind]) continue;
    if (!process.argv[2]) process.exitCode = 1;
    console.log(kind, key.length, key.slice(0, 45), ...new Set(files));
  }
}
