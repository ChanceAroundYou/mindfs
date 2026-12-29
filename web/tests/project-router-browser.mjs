// Run from web/ with node tests/project-router-browser.mjs <empty-output-directory>.
// Bundle the actual workspace. Replace its data service only. No MindFS instance is needed.
import { build } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { resolve } from "node:path";
import { mkdir } from "node:fs/promises";

const outDir = resolve(process.argv[2]);
await mkdir(outDir);
const fixture = resolve("tests/project-router-browser.tsx");
const service = resolve("src/services/task/projectWorkspace.ts");
await build({
  configFile: false,
  publicDir: false,
  base: "./",
  plugins: [react(), tailwindcss(), {
    name: "fixture-project-data",
    enforce: "pre",
    resolveId(source, importer) {
      if (importer === resolve("src/services/prefs/preferences.ts") && source === "../net/api") {
        return "virtual:preferences-api";
      }
      if (importer === resolve("src/services/agent/agents.ts") && source === "../net/api") {
        return "virtual:agent-api";
      }
    },
    load(id) {
      if (id === "virtual:preferences-api") return `
        export const protectedJSON = async (url, options) => {
          if (!url.endsWith("/api/preferences/agent-defaults") || options.method !== "PUT") throw Error(url);
          const change = JSON.parse(options.body);
          (window.preferences ??= []).push(change);
          if (window.delayReset && !change.model) await new Promise(resolve => { window.releaseReset = resolve });
          if (window.failReset && !change.model) throw Error("reset failed");
          const agent = window.snapshot.agents.find(a => a.name === change.agent);
          agent.default_model_source = change.model ? "user" : "config";
          agent.default_model_id = change.model || "other";
          return change;
        };
      `;
      if (id === "virtual:agent-api") return `
        export const protectedAPIReady = () => true;
        export const protectedJSON = async () => window.snapshot.agents.map(
          a => ({ ...a, installed: true, available: true })
        );
      `;
      if (id !== service) return;
      return `
        export class WorkspaceAccessError extends Error {}
        export const requireProjectNode = node => node;
        export const fetchWorkspace = async (root,node,before) => {
          if (root !== "demo" || node !== "local") throw Error("wrong scope");
          return structuredClone(window.readChat ? window.readChat(before) : window.snapshot);
        };
        export async function updateWorkspace(root, node, token, action) {
          window.writes.push({root, node, token, ...action});
          if (window.externalBeforeWrite) {
            Object.assign(window.snapshot, window.externalBeforeWrite);
            window.externalBeforeWrite = undefined;
          }
          if (window.rejectNext || token !== window.snapshot.token) {
            window.rejectNext = false;
            throw Error("conflict");
          }
          if (action.action === "message" && window.acceptChat) return window.acceptChat(action);
          if (action.action === "stop") {
            const current = window.snapshot.messages.find(m => m.id === action.message_id);
            current.state = "stopped";
            window.snapshot.stop_message_id = "";
          }
          if (action.action === "message") {
            await new Promise(resolve => { window.deliver = resolve });
            window.snapshot.stop_message_id = "m7";
            window.snapshot.messages.push({ id: "m7", seq: 2, state: "received", body: action.body });
            return "m7";
          }
          if (action.action === "select_agent") {
            if (action.effort !== undefined) window.snapshot.effort = action.effort;
            if (action.fast_service !== undefined) window.snapshot.fast_service = action.fast_service;
            window.snapshot.model = [action.agent, action.model].filter(Boolean).join(" ");
          }
        }
      `;
    },
  }],
  build: {
    outDir, minify: false, reportCompressedSize: false, emptyOutDir: false, cssCodeSplit: false,
    rollupOptions: { input: fixture, output: { entryFileNames: "workspace.js" } },
  },
});
