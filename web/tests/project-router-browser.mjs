// Run from web/ with node tests/project-router-browser.mjs <empty-output-directory>.
// Bundle the actual workspace and client protocol with a simulated response transport.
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
      if (importer === service && source === "../net/api") return "virtual:workspace-api";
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
      if (id !== "virtual:workspace-api") return;
      return `
        const versions = new Map();
        const fingerprint = value => {
          const key = JSON.stringify(value);
          if (!versions.has(key)) versions.set(key, (versions.size + 1).toString(16).padStart(24, "0"));
          return versions.get(key);
        };
        export async function protectedFetch(url, options) {
          const query = new URL(url, location.href).searchParams;
          const root = query.get("root_id");
          const node = "local";
          if (root !== "demo") throw Error("wrong scope");
          if (options.method !== "POST") {
            const before = Number(query.get("before")) || undefined;
            const snapshot = structuredClone(window.readChat ? window.readChat(before) : window.snapshot);
            if (!query.has("since")) return Response.json(snapshot);
            const { messages, tools, stop_message_id, next_before, activity, internal_turn, reply_pending, session_status, ...view } = snapshot;
            const runtime = { tools, stop_message_id, next_before, activity, internal_turn, reply_pending, session_status };
            const parts = [view, runtime, ...messages].map(fingerprint);
            const revision = parts.join(".");
            const known = query.get("since");
            if (revision === known) {
              window.unchangedReads = (window.unchangedReads ?? 0) + 1;
              return new Response(null, { status: 204 });
            }
            const prev = known.split(".");
            const rows = new Set(prev.slice(2));
            const changed = Object.fromEntries(messages
              .map((row, index) => [index, row])
              .filter(([index]) => !rows.has(parts[index + 2])));
            return Response.json({
              revision, changed, view: parts[0] !== prev[0] ? view : undefined,
              runtime: parts[1] !== prev[1] ? runtime : undefined,
            });
          }
          const { token, ...action } = JSON.parse(options.body);
          const done = id => new Response(null, { status: 204, headers: id ? { "X-Project-Message-ID": id } : {} });
          window.writes.push({root, node, token, ...action});
          if (window.externalBeforeWrite) {
            Object.assign(window.snapshot, window.externalBeforeWrite);
            window.externalBeforeWrite = undefined;
          }
          if (window.rejectNext || token !== window.snapshot.token) {
            window.rejectNext = false;
            return new Response(null, { status: 409 });
          }
          if (action.action === "message" && window.acceptChat) return done(await window.acceptChat(action));
          if (action.action === "stop") {
            const current = window.snapshot.messages.find(m => m.id === action.message_id);
            current.state = "stopped";
            window.snapshot.stop_message_id = "";
          }
          if (action.action === "message") {
            await new Promise(resolve => { window.deliver = resolve });
            window.snapshot.stop_message_id = "m7";
            window.snapshot.messages.push({ id: "m7", seq: 2, state: "received", body: action.body });
            return done("m7");
          }
          if (action.action === "select_agent") {
            if (action.effort !== undefined) window.snapshot.effort = action.effort;
            if (action.fast_service !== undefined) window.snapshot.fast_service = action.fast_service;
            window.snapshot.model = [action.agent, action.model].filter(Boolean).join(" ");
          }
          return done();
        }
      `;
    },
  }],
  build: {
    outDir, minify: false, reportCompressedSize: false, emptyOutDir: false, cssCodeSplit: false,
    rollupOptions: { input: fixture, output: { entryFileNames: "workspace.js" } },
  },
});
