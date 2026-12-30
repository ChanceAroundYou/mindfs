import * as completion from "../src/app/applyTurnCompletion";
import * as steerResult from "../src/app/realtimeWsSteerResult";
import * as streamActivity from "../src/shared/streamActivity";
// 提示音 / 完成未读测试的共用夹具（两个测试文件共享；见 notification-sound-*.test.mjs）。
import fs from "./source-map-fs.mjs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";

export const ROOT = path.resolve(import.meta.dirname, "..");

export function transpile(relPath) {
  const sourcePath = path.resolve(ROOT, relPath);
  return {
    sourcePath,
    source: fs.readFileSync(sourcePath, "utf8"),
    code: ts.transpileModule(fs.readFileSync(sourcePath, "utf8"), {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
    }).outputText,
  };
}

export function makeStorage() {
  const map = new Map();
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => { map.set(k, String(v)); },
    removeItem: (k) => { map.delete(k); },
    clear: () => map.clear(),
    _map: map,
  };
}

export function loadUnread(localStorage, windowStub) {
  const { sourcePath, code } = transpile("src/shared/unreadCompleted.ts");
  const sandbox = { exports: {}, module: { exports: {} }, require: () => ({}), localStorage, window: windowStub };
  vm.runInNewContext(code, sandbox, { filename: sourcePath });
  return sandbox.exports;
}

export function makeWindowStub() {
  const listeners = new Map();
  return {
    listeners,
    addEventListener: (type, cb) => {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(cb);
    },
    removeEventListener: (type, cb) => { listeners.get(type)?.delete(cb); },
    emit: (type, event) => { for (const cb of listeners.get(type) || []) cb(event); },
  };
}
export function makeAudioStub() {
  const oscs = [];
  class FakeCtx {
    constructor() {
      this.state = "running";
      this.currentTime = 0;
      this.destination = {};
    }
    resume() { this.state = "running"; return Promise.resolve(); }
    createOscillator() {
      const osc = {
        type: "sine",
        _freq: 0,
        frequency: {
          setValueAtTime: (v, t) => { osc._freq = v; osc._at = t; },
        },
        connect: () => {},
        start: () => {},
        stop: () => {},
      };
      oscs.push(osc);
      return osc;
    }
    createGain() {
      return {
        gain: { setValueAtTime: () => {}, exponentialRampToValueAtTime: () => {} },
        connect: () => {},
      };
    }
  }
  return { oscs, FakeCtx };
}

export function loadSound(localStorage, audio, document) {
  const { sourcePath, code } = transpile("src/app/useNotificationSound.ts");
  const window = {
    AudioContext: audio.FakeCtx,
    addEventListener: () => {},
    removeEventListener: () => {},
  };
  const react = {
    useCallback: (fn) => fn,
    useEffect: () => {},
    useRef: (init) => ({ current: init }),
  };
  const sandbox = {
    exports: {},
    module: { exports: {} },
    require: (id) => (id === "react" ? react : {}),
    localStorage,
    window,
    document,
  };
  vm.runInNewContext(code, sandbox, { filename: sourcePath });
  return sandbox.exports;
}

// ── WS 接线 ────────────────────────────────────────────────────────

export const NOOP_LOCAL = {
  reloadSessionForReplay: async () => {},
  getReplayTargetsForRoot: () => [],
  replayTargetsForAllRoots: () => {},
  refreshSessionRelatedFiles: () => {},
  handleSessionStreamDone: () => true,
  handleSessionStream: () => {},
  handleSlashCommandStream: () => {},
  handleSlashCommandDone: () => {},
  handleFileChanged: () => {},
  handleFileChangedBatch: () => {},
};

export function loadWsHandlers(localStorage, windowStub, unread, readCalls = []) {
  const { sourcePath, code } = transpile("src/app/realtimeWsHandlers.ts");
  const sandbox = {
    exports: {},
    module: { exports: {} },
    localStorage,
    window: windowStub,
    document: { visibilityState: "visible" },
    require: (id) => {
      if (id.includes("composerReceipts")) return { rejectComposerReceipt: () => {} };
      if (id.includes("shared/unreadCompleted")) return unread;
      if (id.includes("applyTurnCompletion")) return completion;
      if (id.includes("realtimeWsSteerResult")) return steerResult;
      if (id.includes("shared/streamActivity")) return streamActivity;
      if (id.includes("realtimeWsSessionMeta")) return { createSessionMetaHandlers: () => ({}) };
      if (id.includes("realtimeWsTaskHandlers")) return { createRealtimeWsTaskHandlers: () => ({}) };
      if (id.includes("realtimeWsUserMessage")) return { handleSessionUserMessage: () => {} };
      if (id.includes("realtimeWsSessionAccepted")) return { handleSessionAccepted: () => {} };
      if (id.includes("realtimeWsRootChanged")) return { handleRootChanged: () => {} };
      if (id.includes("rootNodeMapOwner")) return { publishRootNodeMap: () => {} };
      if (id.includes("nodeRegistry")) return { applyNodesFromServer: () => {}, syncNodesFromServer: () => {} };
      if (id.includes("appMisc")) return { mapManagedRootsToEntries: () => [], normalizeUpdateState: (v) => v };
      if (id.includes("appPath")) return { rootNodeKey: (...p) => p.join("::") };
      if (id.includes("appTask")) return { normalizeFastService: (v) => v };
      if (id.includes("appSession")) return { normalizeMode: (v) => v };
      if (id.includes("services/session")) return {
        dropTransientExchanges: (s) => s,
        isSamePendingEcho: () => false,
        sessionService: { markCompletionRead: async (...args) => readCalls.push(args) },
      };
      return {};
    },
  };
  vm.runInNewContext(code, sandbox, { filename: sourcePath });
  return { factory: sandbox.exports.createRealtimeWsHandlers, document: sandbox.document, readCalls };
}
export function loadMetaHandlers(localStorage, windowStub, unread) {
  const { sourcePath, code } = transpile("src/app/realtimeWsSessionMeta.ts");
  const sandbox = {
    exports: {},
    module: { exports: {} },
    localStorage,
    window: windowStub,
    require: (id) => {
      if (id.includes("appTask")) return { normalizeFastService: (v) => v };
      if (id.includes("appSession")) return { normalizeMode: (v) => v, normalizeSessionAuxFlags: (v) => v };
      return {};
    },
  };
  vm.runInNewContext(code, sandbox, { filename: sourcePath });
  return sandbox.exports.createSessionMetaHandlers;
}
