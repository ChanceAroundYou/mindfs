// Compare structural copies across files. Run from web; use an exported src tree for history.
import ts from "typescript";
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

const limits = { functions: 240, styles: 180, paths: 32 };
const tags = new Set(["button", "Button", "IconButton", "svg", "Select", "select", "input", "textarea"]);

function record(map, node, file) {
  const key = node.getText().replace(/\s+/g, " ");
  const locations = map.get(key) || [];
  locations.push(file);
  map.set(key, locations);
}

export function auditUI(files, readSource, parseSource = (file, source) =>
  ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true)) {
  const counts = { files: 0, lines: 0 };
  const groups = { functions: new Map(), styles: new Map(), paths: new Map() };

  for (const file of files) {
    const source = readSource(file);
    const parsed = parseSource(file, source);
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
        if (name === "style" && value?.expression && ts.isObjectLiteralExpression(value.expression)) {
          record(groups.styles, value.expression, file);
        }
        if (name === "d" && value && ts.isStringLiteral(value)) {
          record(groups.paths, value, file);
        }
      }
      ts.forEachChild(node, walk);
    }

    walk(parsed);
  }

  const groupCounts = {};
  const violations = [];
  for (const [kind, map] of Object.entries(groups)) {
    const duplicates = [...map].filter(([key, locations]) =>
      new Set(locations).size > 1 && (kind !== "functions" || key.length >= limits.functions));
    groupCounts[kind] = duplicates.length;
    for (const [key, locations] of duplicates) {
      if (key.length >= limits[kind]) violations.push({ kind, key, locations: [...new Set(locations)] });
    }
  }

  return { counts, groupCounts, violations };
}

function runCLI() {
  const root = process.argv[2] || "src";
  const files = readdirSync(root, { recursive: true }).filter((file) => /\.tsx?$/.test(file)).sort();
  const result = auditUI(files, (file) => readFileSync(join(root, file), "utf8"));
  console.log(result.counts);
  for (const [kind, count] of Object.entries(result.groupCounts)) console.log(kind, "cross-file groups", count);
  for (const { kind, key, locations } of result.violations) {
    console.log(kind, key.length, key.slice(0, 45), ...locations);
  }
  if (!process.argv[2] && result.violations.length > 0) process.exitCode = 1;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) runCLI();
