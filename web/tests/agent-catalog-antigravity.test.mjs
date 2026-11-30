import { test } from "vitest";
import assert from "node:assert/strict";
import { readFileSync, statSync } from "./source-map-fs.mjs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "../..");

test("agent catalog ships Antigravity instead of Gemini CLI", () => {
  const catalog = JSON.parse(readFileSync(join(ROOT, "agents.json"), "utf8"));
  const agents = Array.isArray(catalog.agents) ? catalog.agents : [];
  const antigravity = agents.find((agent) => agent.name === "antigravity");

  assert.ok(antigravity, "agents.json must define antigravity");
  assert.equal(antigravity.command, "agy");
  assert.equal(antigravity.protocol, "acp");
  assert.deepEqual(antigravity.args, ["acp"]);
  assert.ok(
    antigravity.installCommands?.some((entry) =>
      (Array.isArray(entry.os) ? entry.os : [entry.os]).includes("linux") &&
      entry.command.includes("antigravity.google/cli/install.sh"),
    ),
    "antigravity must install the official agy CLI",
  );
  assert.ok(
    antigravity.updateCommands?.some((entry) => entry.command === "agy update"),
    "antigravity must update through the official agy CLI",
  );
  assert.ok(
    antigravity.configBackup?.fileSources?.includes("~/.gemini/antigravity-cli/settings.json"),
    "antigravity must back up the Antigravity CLI settings",
  );
  assert.ok(
    agents.every((agent) => agent.name !== "gemini"),
    "agents.json must not keep the Gemini CLI agent",
  );

  const raw = JSON.stringify(catalog);
  assert.doesNotMatch(raw, /@google\/gemini-cli/);
  assert.doesNotMatch(raw, /--experimental-acp/);
  assert.doesNotMatch(raw, /agy-acp/);

  const icon = readFileSync(join(ROOT, "web/src/components/agent/AgentIcon.tsx"), "utf8");
  assert.match(icon, /antigravity:\s*\{\s*src:\s*'antigravity\.svg'/);
  assert.doesNotMatch(icon, /gemini/i);
  assert.ok(
    statSync(join(ROOT, "web/public/assets/agents/antigravity.svg")).isFile(),
    "antigravity icon asset must exist",
  );
});