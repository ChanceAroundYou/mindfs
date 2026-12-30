import { beginReplySnapshot, consumeLedger } from "../src/shared/sessionRevision";
import assert from "node:assert/strict";
import { test } from "vitest";
import { createSessionWrites } from "./sessionWritesHarness.mjs";
import {
  makeStorage,
  makeWindowStub,
  loadUnread,
  makeAudioStub,
  loadSound,
  loadWsHandlers,
  loadMetaHandlers,
  NOOP_LOCAL,
} from "./notificationSoundHarness.mjs";

// 提示音接线与「需要介入」判定（G-KA）；未读存储与提示音合成见
// notification-sound-and-unread.test.mjs。
test("三类事件各有独立音型：完成上行、介入双击、出错下行", () => {
  const localStorage = makeStorage();
  const audio = makeAudioStub();
  const sound = loadSound(localStorage, audio);
  sound.saveNotificationSettings({
    ...sound.notificationSoundDefaults,
    events: { complete: true, intervene: true, error: true },
  });
  const { play } = sound.useNotificationSound();

  const capture = (event) => {
    audio.oscs.length = 0;
    play(event);
    // 每个事件至少两个音符 —— 单音在嘈杂环境里和系统提示分不开
    return audio.oscs.map((o) => o._freq);
  };

  const complete = capture("complete");
  const intervene = capture("intervene");
  const error = capture("error");

  assert.ok(complete.length >= 2 && intervene.length >= 2 && error.length >= 2);
  assert.ok(
    complete[complete.length - 1] > complete[0],
    "完成音必须上行（收束感），不能和出错混淆",
  );
  assert.ok(error[error.length - 1] < error[0], "错误音必须下行");
  assert.equal(
    new Set([complete.join(), intervene.join(), error.join()]).size,
    3,
    "三类音型两两不同，闭着眼也分得清",
  );
  assert.ok(
    Math.max(...error) < Math.min(...complete),
    "错误音整体低于完成音（闷），这是两个维度里的音高维度",
  );
});

test("设置项真的能关掉声音：总开关与逐事件开关都生效", () => {
  const localStorage = makeStorage();
  const audio = makeAudioStub();
  const sound = loadSound(localStorage, audio);
  const { play } = sound.useNotificationSound();

  play("complete");
  assert.equal(audio.oscs.length, 0, "默认完成事件静音");
  play("intervene");
  assert.ok(audio.oscs.length > 0, "提问与审批仍保留提示音");

  audio.oscs.length = 0;
  sound.saveNotificationSettings({
    ...sound.notificationSoundDefaults,
    events: { complete: false, intervene: true, error: true },
  });
  play("complete");
  assert.equal(audio.oscs.length, 0, "关掉「任务完成」后该事件静音");
  play("error");
  assert.ok(audio.oscs.length > 0, "关一个事件不能连坐其它事件");

  audio.oscs.length = 0;
  sound.saveNotificationSettings({ ...sound.notificationSoundDefaults, enabled: false });
  play("intervene");
  assert.equal(audio.oscs.length, 0, "总开关关闭后一律静音");

  // 存的是 localStorage：刷新页面后设置仍在
  assert.equal(JSON.parse(localStorage.getItem("mindfs.notify.sound")).enabled, false);
  assert.equal(sound.loadNotificationSettings().events.complete, false, "缺字段回落静音完成事件的默认值");
});

test("后台标签页交给系统通知，前台仍播放需要处理的提示音", () => {
  const storage = makeStorage();
  const audio = makeAudioStub();
  const document = { visibilityState: "hidden" };
  const sound = loadSound(storage, audio, document);
  const { play } = sound.useNotificationSound();
  document.visibilityState = "hidden";
  play("intervene");
  assert.equal(audio.oscs.length, 0);
  document.visibilityState = "visible";
  play("intervene");
  assert.ok(audio.oscs.length > 0);
});

test("session.done：非当前会话 → 完成音 + 未读点", () => {
  const localStorage = makeStorage();
  const sound = [];
  const unread = loadUnread(localStorage, makeWindowStub());
  const readCalls = [];
  const { factory, document } = loadWsHandlers(localStorage, makeWindowStub(), unread, readCalls);
  const ctx = {
    refs: {
      currentRootIdRef: { current: "proj" },
      currentRootNodeIdRef: { current: "pc" },
      selectedSessionRef: { current: { key: "other" } },
      sessionCacheRef: { current: {} },
      sessionsRef: { current: [] },
      drawerSessionByRootRef: { current: {} },
      pendingBySessionRef: { current: {} },
      pendingRequestRef: { current: {} },
      queuedMessagesBySessionRef: { current: {} },
      queueFrozenBySessionRef: { current: {} },
      optimisticDequeuedIdsRef: { current: {} },
    },
    setters: {
      setMultiProjectSessionPending: () => {},
sessionWrites: createSessionWrites({ read: () => [], write: () => {} }),
      setDrawerSessionForRoot: () => {},
      setSelectedSession: () => {},
      setQueueVersion: () => {},
    },
    actions: {
      getNodeIdForRoot: () => "pc",
      playNotificationSound: (event) => sound.push(event),
      resolveRootForSessionKey: () => "",
      scheduleSessionListReload: () => Promise.resolve(),
      bumpCacheVersion: () => {},
      loadSessionsForRoot: () => Promise.resolve(),
    },
    values: {
      multiProjectSessionsEnabled: false,
      rootSessionKey: (r, k) => `${r}::${k}`,
      scopedRootKey: (r) => r,
      t: (k) => k,
    },
  };
  document.visibilityState = "visible";
  let finishes = 0;
  const handlers = factory(ctx, {...NOOP_LOCAL, handleSessionStreamDone: () => { finishes++; }});

  let groups = [{rootId:'proj', _nodeId:'pc', sessions:[{key:'s1'}]}];
  ctx.setters.setMultiProjectSessionGroups = f => {groups=f(groups)};
  const done = {root_id:'proj', session_key:'s1', epoch:'service', revision:12, updated_at:'2026-12-22T10:00:00Z'};
  handlers["session.done"]({}, done);
  assert.equal(groups[0].sessions[0].updated_at, done.updated_at);
  handlers["session.done"]({}, {...done, revision:11});
  assert.deepEqual(sound, [], "会话完成静音");
  assert.deepEqual(
    Object.keys(JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"))),
    ["pc::proj::s1"],
    "没在看的会话完成 → 标未读（这就是「灭灯 + 未读点」里的未读点）",
  );

  // 正在看的会话：音照响（用户可能正看着别处），但**不能**标未读 ——
  // 标了还得再点一次才灭，等于凭空多一个红点。
  const snapshot = {epoch:'service', revision:14, completedEpoch:'service', completedSeq:1};
  beginReplySnapshot('pc')(snapshot);
  consumeLedger('pc', snapshot, {});
  consumeLedger('pc', {...snapshot, completedSeq:2, completed:[{seq:2,rootId:'proj',sessionKey:'s1'}]}, {});
  const late = {...done, revision:14, completion_seq:2, updated_at:'2026-12-22T11:00:00Z'};
  handlers['session.done']({}, late);
  handlers['session.done']({}, late);
  assert.equal(finishes, 2, 'ledger-first must still settle the WS cache exactly once');
  assert.equal(groups[0].sessions[0].updated_at, late.updated_at);
  assert.deepEqual(sound, [], "重复完成事件静音");
  sound.length = 0;
  ctx.refs.selectedSessionRef.current = { key: "s2" };
  handlers["session.done"]({}, { root_id: "proj", session_key: "s2" });
  assert.deepEqual(sound, [], "正在查看的会话完成静音");
  assert.deepEqual(
    Object.keys(JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"))),
    ["pc::proj::s1"],
    "正在看的会话不标未读",
  );
  assert.deepEqual(readCalls, [["proj", "s2", "pc"]], "正在看的完成要上报已读回执给其他设备");

  // 页面在后台：即使「选中」还是它，人也看不见 —— 必须标未读。
  document.visibilityState = "hidden";
  handlers["session.done"]({}, { root_id: "proj", session_key: "s2" });
  assert.ok(
    Object.keys(JSON.parse(localStorage.getItem("mindfs.unreadCompleted.v3"))).includes("pc::proj::s2"),
    "后台标签页里完成的会话必须标未读",
  );
});

test("session.error：请求没发出去要响错误音，且只对有 pending 的请求响", () => {
  const localStorage = makeStorage();
  const sound = [];
  const unread = loadUnread(localStorage, makeWindowStub());
  const { factory } = loadWsHandlers(localStorage, makeWindowStub(), unread);
  const pendingRequestRef = { current: { req1: { rootId: "proj", sessionKey: "s1" } } };
  const ctx = {
    refs: {
      currentRootIdRef: { current: "proj" },
      currentRootNodeIdRef: { current: "pc" },
      selectedSessionRef: { current: null },
      sessionCacheRef: { current: {} },
      sessionsRef: { current: [] },
      drawerSessionByRootRef: { current: {} },
      pendingBySessionRef: { current: {} },
      pendingRequestRef,
      queuedMessagesBySessionRef: { current: {} },
      queueFrozenBySessionRef: { current: {} },
      optimisticDequeuedIdsRef: { current: {} },
    },
    setters: { setMultiProjectSessionPending: () => {} },
    actions: { playNotificationSound: (e) => sound.push(e) },
    values: { scopedRootKey: (r) => r, rootSessionKey: (r, k) => `${r}::${k}`, multiProjectSessionsEnabled: false },
  };
  const handlers = factory(ctx, NOOP_LOCAL);

  handlers["session.error"]({}, { request_id: "nope" });
  assert.deepEqual(sound, [], "对不上 pending 的 error 帧不当成用户可见的失败");

  handlers["session.error"]({}, { request_id: "req1" });
  assert.deepEqual(sound, ["error"], "发送失败必须响错误音");
  assert.equal(pendingRequestRef.current.req1, undefined, "错误帧消费掉 pending");
});

// ── 需要介入 ───────────────────────────────────────────────────────

test("ask_user_waiting 只在 false→true 那一下响介入音", () => {
  const localStorage = makeStorage();
  const sound = [];
  const unread = loadUnread(localStorage, makeWindowStub());
  const createSessionMetaHandlers = loadMetaHandlers(localStorage, makeWindowStub(), unread);
  const sessionCacheRef = {
    current: {
      "proj::s1": { key: "s1", root_id: "proj", exchanges: [] },
    },
  };
  const ctx = {
    refs: {
      boundSessionByRootRef: { current: {} },
      selectedSessionRef: { current: null },
      sessionCacheRef,
      sessionsRef: { current: [{ key: "s1", aux_flags: {} }] },
    },
    setters: {
      setDrawerSessionForRoot: () => {},
      setSelectedSession: () => {},
      sessionWrites: createSessionWrites({ read: () => ctx.refs.sessionsRef.current, write: (next) => { ctx.refs.sessionsRef.current = next; } }),
    },
    actions: {
      bumpCacheVersion: () => {},
      loadSessionsForRoot: () => Promise.resolve(),
      playNotificationSound: (e) => sound.push(e),
      refreshTaskWorktree: () => {},
      refreshTasksForRelatedSession: () => {},
      scheduleMultiProjectSessionReload: () => {},
      updateSessionRelatedWorktreeForKey: () => {},
    },
    values: {
      multiProjectSessionsEnabled: false,
      rootSessionKey: (r, k) => `${r}::${k}`,
      scopedRootKey: (r) => r,
    },
  };
  const handlers = createSessionMetaHandlers(ctx, { refreshSessionRelatedFiles: () => {} });
  const frame = (waiting) => ({
    root_id: "proj",
    session: { key: "s1", updated_at: "2026-10-25T00:00:00Z", aux_flags: { ask_user_waiting: waiting } },
  });

  handlers["session.meta.updated"]({}, frame(false));
  assert.deepEqual(sound, [], "一开始没在等，不该响");

  handlers["session.meta.updated"]({}, frame(true));
  assert.deepEqual(sound, ["intervene"], "轮到用户了 → 介入音");

  // 同一个提问会随 meta 广播重复下发：重复的 true 不能再响。
  handlers["session.meta.updated"]({}, frame(true));
  assert.deepEqual(sound, ["intervene"], "重复广播不连响");

  handlers["session.meta.updated"]({}, frame(false));
  handlers["session.meta.updated"]({}, frame(true));
  assert.deepEqual(sound, ["intervene", "intervene"], "答完再问是新的介入，必须再响");
  assert.equal(
    ctx.refs.sessionsRef.current[0].aux_flags.ask_user_waiting,
    true,
    "列表项 aux 就地更新（aux 不改 updated_at，增量拉带不回来）",
  );
});

test("音频恢复期间切到后台不会追加页面声音", async () => {
  const storage = makeStorage();
  const audio = makeAudioStub();
  let resume;
  const BaseCtx = audio.FakeCtx;
  audio.FakeCtx = class extends BaseCtx {
    constructor() { super(); this.state = "suspended"; }
    resume() {
      return new Promise(resolve => { resume = () => { this.state = "running"; resolve(); }; });
    }
  };
  const doc = { visibilityState: "visible" };
  const sound = loadSound(storage, audio, doc);
  const { play } = sound.useNotificationSound();
  play("intervene");
  assert.equal(typeof resume, "function");
  doc.visibilityState = "hidden";
  resume();
  await Promise.resolve();
  assert.equal(audio.oscs.length, 0);
});
