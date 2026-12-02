import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "vitest";

test("角色徽标以节点表 role 兜底，而不是只信一次探活", () => {
  const root = path.resolve(import.meta.dirname, "..");
  const hook = fs.readFileSync(path.join(root, "src/components/account/useNodeManagerPanel.ts"), "utf8");
  const panel = fs.readFileSync(path.join(root, "src/components/account/NodeManagerPanel.tsx"), "utf8")
    + fs.readFileSync(path.join(root, "src/components/account/NodeManagerRow.tsx"), "utf8");
  const registry = fs.readFileSync(path.join(root, "src/services/net/nodeRegistry.ts"), "utf8");

  assert.match(registry, /export function learnNodeRole\(nodeId: string, role: string\): boolean/);
  assert.match(hook, /learnNodeRole\(n\.id, normalized\)/);

  assert.match(hook, /const nodeRole = \(node: NodeConnection\): NormalizedNodeRole/);
  assert.match(hook, /nodeRoles\[node\.id\] \|\| node\.role/);
  assert.match(hook, /const statusLabel = \(node: NodeConnection\)/);
  assert.match(hook, /const roleLabel = \(node: NodeConnection\)/);
  assert.match(panel, /statusLabel\(node\)/);
  assert.match(panel, /roleLabel\(node\)/);
  assert.match(panel, /nodeRole\(node\)/);
});