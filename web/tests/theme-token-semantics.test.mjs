import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("theme tokens separate readable status text from fills and define shared control geometry", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const styles = path.join(root, "src/styles");
  const light = fs.readFileSync(path.join(styles, "tokens.css"), "utf8");
  const dark = fs.readFileSync(path.join(styles, "themeDark.css"), "utf8");
  const moss = fs.readFileSync(path.join(styles, "themeMoss.css"), "utf8");
  const meadow = fs.readFileSync(path.join(styles, "themeMeadow.css"), "utf8");
  const buttons = fs.readFileSync(path.join(styles, "buttons.css"), "utf8");

  for (const [name, theme] of [["light", light], ["dark", dark], ["moss", moss], ["meadow", meadow]]) {
    for (const token of ["--status-ok-text", "--status-warn-text", "--status-bad-text", "--danger-fill"]) {
      assert.match(theme, new RegExp(`${token}:\\s*#[0-9a-f]{6}`, "i"), `${name} must define ${token}`);
    }
  }
  for (const token of ["--space-1", "--space-2", "--space-3", "--space-4", "--space-6", "--space-8", "--radius-sm", "--radius-md", "--radius-lg", "--control-height-sm", "--control-height-md", "--control-height-lg"]) {
    assert.match(light, new RegExp(`${token}:\\s*\\d+px`), `shared token ${token} must exist`);
  }
  assert.match(buttons, /height: var\(--control-height-sm\)/);
  assert.match(buttons, /padding: 0 var\(--space-2\)/);
  assert.match(buttons, /border-radius: var\(--radius-md\)/);
  assert.doesNotMatch(buttons, /var\(--danger-color|var\(--status-good/);
});

test("secondary text meets 4.5:1 contrast against each theme's panel surface", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const styles = path.join(root, "src/styles");
  const sources = {
    light: fs.readFileSync(path.join(styles, "tokens.css"), "utf8"),
    dark: fs.readFileSync(path.join(styles, "themeDark.css"), "utf8"),
    moss: fs.readFileSync(path.join(styles, "themeMoss.css"), "utf8"),
    meadow: fs.readFileSync(path.join(styles, "themeMeadow.css"), "utf8"),
  };
  const backgrounds = { light: "#ffffff", dark: "#020617", moss: "#ffffff", meadow: "#ffffff" };
  const channel = (hex, offset) => parseInt(hex.slice(offset, offset + 2), 16) / 255;
  const luminance = (hex) => {
    const [r, g, b] = [1, 3, 5].map((offset) => channel(hex, offset)).map((value) =>
      value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4,
    );
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  for (const [theme, source] of Object.entries(sources)) {
    const text = source.match(/--text-secondary:\s*(#[0-9a-f]{6})/i)?.[1];
    assert.ok(text, `${theme} must set --text-secondary`);
    const values = [luminance(text), luminance(backgrounds[theme])].sort((a, b) => b - a);
    const ratio = (values[0] + 0.05) / (values[1] + 0.05);
    assert.ok(ratio >= 4.5, `${theme} contrast is ${ratio.toFixed(2)}:1`);
  }
});
