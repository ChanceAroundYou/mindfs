import { test, expect, vi } from 'vitest';
import { useReplyingSessionPoll } from '../src/app/useReplyingSessionPoll';
import { useMultiProjectSessions } from '../src/app/useMultiProjectSessions';
import { mergeSessionItems } from '../src/services/session/sessionListMerge';
import { scopeSessionKey } from '../src/shared/scope';
import { noteStreamActivity } from '../src/shared/streamActivity';

const net = vi.hoisted(() => ({ ids: [], replying: vi.fn(), list: vi.fn() }));
vi.mock('react', () => ({ useRef: current => ({current}), useCallback: fn => fn, useEffect: fn => fn() }));
vi.mock('../src/services/net/api', () => ({ protectedAPIReady: () => true, protectedJSON: net.replying, withNodeRetry: fn => fn() }));
vi.mock('../src/services/net/base', () => ({appPath: (_, nid) => nid}));
vi.mock('../src/services/net/nodeRegistry', () => ({getNodes: () => net.ids.map(id => ({id}))}));
vi.mock('../src/services/net/replyPoller', () => ({dismissNativeReplyNotification: vi.fn()}));
vi.mock('../src/services/session', () => ({sessionService: { fetchMultiRootSessions: net.list }}));
vi.mock('../src/app/appPath', () => ({rootNodeKey: (nid, root) => `${nid}::${root}`}));
vi.mock('../src/i18n', () => ({useI18n: () => ({})}));

function poll(ids) {
  net.ids = ids;
  const pending = {current: {}};
  const {refreshMultiProjectReplyingSessions: refresh} = useReplyingSessionPoll({
    multiProjectPendingRef: pending, multiProjectAwaitingRef: {current: {}},
    managedRootByKeyRef: {current: {}}, currentRootNodeIdRef: {current: ids[0]},
    multiProjectSessionsEnabled: false, setMultiProjectPendingByKey: vi.fn(),
    setMultiProjectAwaitingByKey: vi.fn(), setMultiProjectSessionGroups: vi.fn(),
  });
  return {refresh, pending};
}
const running = [{rootId: 'r', sessionKey: 's', active: true}];
const flush = () => new Promise(resolve => setImmediate(resolve));

test('a slow node cannot block another node’s status or its next poll', async () => {
  const {refresh, pending} = poll(['fast', 'slow']);
  const slow = Promise.withResolvers();
  let active = true;
  net.replying.mockImplementation(async n => n === 'slow' ? slow.promise : {sessions: active ? running : []});
  const first = refresh();
  await flush();
  const key = scopeSessionKey('fast','r','s');
  expect(pending.current[key]).toBe(true);
  active = false;
  await refresh();
  expect(pending.current[key]).toBeFalsy();
  slow.resolve({sessions: running});
  await first;
  expect(pending.current[scopeSessionKey('slow','r','s')]).toBe(true);
  expect(pending.current[key]).toBeFalsy();
});

test('versioned empty snapshots supersede activity TTL and reject old active responses even after restart', async () => {
  const {refresh, pending} = poll(['restart']);
  const key = scopeSessionKey('restart','r','s');
  async function step(epoch, revision, sessions, expected) {
    net.replying.mockResolvedValue({epoch, revision, sessions});
    await refresh();
    expect(!!pending.current[key]).toBe(expected);
  }
  await step('one', 7, running, true);
  noteStreamActivity(key);
  await step('one', 8, [], false);
  await step('one', 7, running, false);
  await step('two', 1, running, true);
  await step('one', 9, [], true);
  await step('two', 2, [], false);
});

test('node lists publish independently and stale rows cannot rewind the card clock', async () => {
  net.ids = ['A', 'B'];
  const slow = Promise.withResolvers();
  const updated_at = '2026-12-22T00:02:00Z';
  let groups = [{_nodeId: 'A', rootId:'r', sessions: [{key:'s', updated_at}]}];
  net.list.mockImplementation(async (_, nid) => nid === 'B' ? slow.promise : [{
    rootId:'r', items:[{key:'s', name: 'current', updated_at:'2026-12-22T00:01:00Z'}], pinnedItems: [],
  }]);
  const list = useMultiProjectSessions({
    multiProjectSessionsEnabled:true,managedRootByKeyRef:{current:{}},multiProjectLoadSeqRef:{current:0},
    multiProjectPendingRef:{current:{}},setMultiProjectSessionsLoading:vi.fn(),applyPinSnapshot:x=>x,
    applyPendingToMultiProjectGroups:x=>x,setMultiProjectSessionGroups:f=>groups=f(groups),
  });
  const first = list.loadMultiProjectSessionGroups();
  await flush();
  expect(groups[0].sessions[0].name).toBe('current');
  expect(groups[0].sessions[0].updated_at).toBe(updated_at);
  slow.resolve([{rootId:'r', items:[{key:'s',name:'other'}],pinnedItems:[]}]);
  await first;
  expect(groups.map(g=>g._nodeId)).toEqual(['A','B']);
});

test('a stale unpinned row cannot rewind the clock in the incremental list', () => {
  const newer = {key:'s',updated_at:'2026-12-22T00:02:00Z'};
  const older = {key:'s',updated_at:'2026-12-22T00:01:00Z'};
  expect(mergeSessionItems([newer],[older])[0].updated_at).toEqual(newer.updated_at);
});


test('background-only rows never light the main execution; stale ETag cache cannot resurrect WS-completed sessions', async () => {
  const {acceptSessionRevision} = await import('../src/shared/sessionRevision');
  const {refresh, pending} = poll(['etag']);
  const key = scopeSessionKey('etag','r','s');
  const old = {epoch:'e', revision:42, sessions:running};
  net.replying.mockResolvedValue(old);
  await refresh();
  expect(pending.current[key]).toBe(true);
  expect(acceptSessionRevision('etag','r','s',{epoch:'e',revision:43})).toBe(true);
  pending.current = {};
  // protectedJSON returns the exact cached payload on 304.
  await refresh();
  expect(pending.current[key]).toBeFalsy();
  net.replying.mockResolvedValue({epoch:'e',revision:44,sessions:[{...running[0],status:'replying',background:true}]});
  await refresh();
  expect(pending.current[key]).toBeFalsy();
});

test('legacy response started before done cannot reverse it', async () => {
  const {acceptSessionRevision} = await import('../src/shared/sessionRevision');
  const {refresh, pending} = poll(['legacy']);
  const slow = Promise.withResolvers();
  net.replying.mockReturnValue(slow.promise);
  const first = refresh();
  acceptSessionRevision('legacy','r','s',{});
  slow.resolve({sessions:running});
  await first;
  expect(pending.current).toEqual({});
});

test('a cached HTTP snapshot does not revoke the duplicate-event fence for the same revision', async () => {
  const {acceptSessionRevision,beginReplySnapshot} = await import('../src/shared/sessionRevision');
  const packet = {epoch:'e',revision:4};
  expect(acceptSessionRevision('dedup','r','s',packet)).toBe(true);
  expect(beginReplySnapshot('dedup')(packet)).toBe(true);
  expect(acceptSessionRevision('dedup','r','s',packet)).toBe(false);
});


test('physical direct/relay duplicates stay unique after independent list commits', async () => {
  net.ids = ['direct', 'relay'];
  let groups = [];
  net.list.mockImplementation(async (_, nid) => [{rootId:'r', items:[{key:'s', name:nid}], pinnedItems:[]}]);
  const list = useMultiProjectSessions({
    multiProjectSessionsEnabled:true, managedRootByKeyRef:{current:{'direct::r':{root_path:'/shared'},'relay::r':{root_path:'/shared'}}},
    multiProjectLoadSeqRef:{current:0}, multiProjectPendingRef:{current:{}},setMultiProjectSessionsLoading:vi.fn(),applyPinSnapshot:x=>x,
    applyPendingToMultiProjectGroups:x=>x,setMultiProjectSessionGroups:f=>groups=f(groups),
  });
  await list.loadMultiProjectSessionGroups();
  expect(groups.length).toEqual(1);
});
