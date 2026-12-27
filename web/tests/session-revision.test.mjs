import { test, expect, vi } from 'vitest';
import { useReplyingSessionPoll } from '../src/app/useReplyingSessionPoll';
import { useMultiProjectSessions } from '../src/app/useMultiProjectSessions';
import { mergeSessionItems } from '../src/services/session/sessionListMerge';
import { scopeSessionKey } from '../src/shared/scope';
import { noteStreamActivity } from '../src/shared/streamActivity';

const net = vi.hoisted(() => ({ ids: [], user: null, replying: vi.fn(), list: vi.fn() }));
vi.mock('../src/services/net/authGate', () => ({currentUser: () => net.user}));
vi.mock('react', () => ({ useRef: current => ({current}), useCallback: fn => fn, useEffect: fn => fn() }));
vi.mock('../src/services/net/api', () => ({ protectedAPIReady: () => true, protectedJSON: net.replying, withNodeRetry: fn => fn() }));
vi.mock('../src/services/net/base', () => ({appPath: (url, nid) => { net.url = url; return nid; }}));
vi.mock('../src/services/net/nodeRegistry', () => ({getNodes: () => net.ids.map(id => ({id}))}));
vi.mock('../src/services/net/replyPoller', () => ({dismissNativeReplyNotification: vi.fn()}));
vi.mock('../src/services/session', () => ({sessionService: { markCompletionRead:vi.fn(), fetchMultiRootSessions: net.list }}));
vi.mock('../src/app/appPath', () => ({rootNodeKey: (nid, root) => `${nid}::${root}`}));
vi.mock('../src/i18n', () => ({useI18n: () => ({})}));

function poll(ids, options = {}) {
  net.ids = ids;
  const pending = {current: {}};
  const {refreshMultiProjectReplyingSessions: refresh} = useReplyingSessionPoll({
    multiProjectPendingRef: pending, multiProjectAwaitingRef: {current: {}},
    managedRootByKeyRef: {current: {}}, currentRootNodeIdRef: {current: ids[0]},
    multiProjectSessionsEnabled: false, setMultiProjectPendingByKey: vi.fn(),
    setMultiProjectAwaitingByKey: vi.fn(), setMultiProjectSessionGroups: vi.fn(), ...options,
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

import { applyTurnCompletion } from '../src/app/applyTurnCompletion';
import { beginReplySnapshot } from '../src/shared/sessionRevision';

test('unrelated snapshot does not consume another session’s completion', () => {
  beginReplySnapshot('late')({epoch:'e',revision:16});
  const done = () => applyTurnCompletion({},'late','r','s',{epoch:'e',revision:15});
  expect(done()).toBe(true);
  expect(done()).toBe(false);
});

test('missed idle-to-idle turn, WS races, silent/read rows and next execution', async () => {
  const sound = vi.fn(), anchor = vi.fn(), reload = vi.fn();
  const {refresh} = poll(['ledger'], {playCompletionSound:sound, onSelectedSessionCompleted:anchor,
    scheduleMultiProjectSessionReload:reload,selectedSessionRef:{current:{key:'s',_nodeId:'ledger'}}});
  const step = async (seq, rows, sessions=[]) => {
    net.replying.mockResolvedValue({epoch:'e',revision:seq*2,completedEpoch:'e',completedSeq:seq,sessions,
      completed:rows?.map(row=>({rootId:'r',sessionKey:'s',...row}))});
    await refresh();
  };
  await step(5);
  expect(net.url).not.toContain('completed_since=');
  await step(6,[{seq:6}]);
  expect(net.url).toContain('completed_since=5');
  expect(anchor).toHaveBeenCalledTimes(1);
  expect(sound).toHaveBeenCalledTimes(1);
  const done = seq => applyTurnCompletion({},'ledger','r','s',{epoch:'e',revision:2*seq,completion_seq:seq});
  expect(done(6)).toBe('settle');
  expect(done(6)).toBe(false);
  expect(done(7)).toBe(true);
  await step(7,[{seq:7}]);
  expect(anchor).toHaveBeenCalledTimes(1);
  await step(8,[{seq:8}],running);
  expect(anchor).toHaveBeenCalledTimes(1);
  await step(9,[{seq:9,read:true}]);
  expect(net.url).toContain('completed_since=8');
  await step(10,[{seq:10,silent:true}]);
  await step(11,[{seq:11,subSession:true}]);
  expect(sound).toHaveBeenCalledTimes(1);
  expect(reload).toHaveBeenCalled();
});

test('seeding the cursor is not consumption of a live done in flight', async () => {
  const {refresh} = poll(['seed']);
  net.replying.mockResolvedValue({epoch:'e',revision:16,sessions:[],completedEpoch:'e',completedSeq:9});
  await refresh();
  const done = () => applyTurnCompletion({},'seed','r','s',{epoch:'e',revision:15,completion_seq:9});
  expect(done()).toBe(true);
  expect(done()).toBe(false);
});

test('truncated ledger and restart reconcile only idle selection without inferred alerts', async () => {
  const reload = vi.fn(), anchor = vi.fn(), sound = vi.fn();
  const {refresh} = poll(['gap'], {playCompletionSound:sound, onSelectedSessionCompleted:anchor,
    scheduleMultiProjectSessionReload:reload, selectedSessionRef:{current:{key:'s',root_id:'r',_nodeId:'gap'}}});
  const step = async (epoch, seq, completed, sessions=[]) => {
    net.replying.mockResolvedValue({epoch,revision:seq+1,completedEpoch:epoch,completedSeq:seq,completed,sessions});
    await refresh();
  };
  await step('a', 2);
  expect(reload).not.toHaveBeenCalled();
  await step('a', 6, [{seq:6,kind:'task:done'}]);
  expect(anchor).toHaveBeenCalledWith({nodeId:'gap',rootId:'r',sessionKey:'s'});
  await step('a', 6, [{seq:6,kind:'task:done'}]);
  expect(reload).toHaveBeenCalledTimes(1);
  await step('b', 0, []);
  expect(anchor).toHaveBeenCalledTimes(2);
  await step('b', 3, [], running);
  expect(anchor).toHaveBeenCalledTimes(2);
  expect(reload).toHaveBeenCalledTimes(3);
  expect(sound).not.toHaveBeenCalled();
});

test('overlapping node list loads coalesce and an invalidation publishes a newer snapshot', async () => {
  net.ids = ['flight-a', 'flight-b'];
  net.list.mockReset();
  const first = Promise.withResolvers();
  let groups = [{_nodeId:'flight-b', rootId:'old', sessions:[]}];
  net.list.mockImplementation(async (_, nid) => {
    if (nid === 'flight-b') throw new Error('offline');
    if (net.list.mock.calls.filter(([, node]) => node === 'flight-a').length === 1) return first.promise;
    return [{rootId:'r', items:[{key:'new',name:'new'}], pinnedItems:[]}];
  });
  const list = useMultiProjectSessions({
    multiProjectSessionsEnabled:true,managedRootByKeyRef:{current:{}},multiProjectLoadSeqRef:{current:0},
    multiProjectPendingRef:{current:{}},setMultiProjectSessionsLoading:vi.fn(),applyPinSnapshot:x=>x,
    notifyNodeLoadFailedRef:{current:vi.fn()},applyPendingToMultiProjectGroups:x=>x,
    setMultiProjectSessionGroups:f=>groups=f(groups),
  });
  const initial = list.loadMultiProjectSessionGroups();
  const duplicate = list.loadMultiProjectSessionGroups();
  await flush();
  const invalidated = list.loadMultiProjectSessionGroups('flight-a', true);
  first.resolve([{rootId:'r', items:[{key:'old',name:'old'}], pinnedItems:[]}]);
  await Promise.all([initial, duplicate, invalidated]);
  expect(net.list.mock.calls.filter(([, n]) => n === 'flight-a')).toHaveLength(2);
  expect(net.list.mock.calls.filter(([, n]) => n === 'flight-b')).toHaveLength(1);
  expect(groups.find(g => g._nodeId === 'flight-a').sessions[0].key).toBe('new');
  expect(groups.find(g => g._nodeId === 'flight-b')._unreachable).toBe(true);
  net.list.mockResolvedValue([]);
  await list.loadMultiProjectSessionGroups('flight-a');
  expect(groups.some(g => g._nodeId === 'flight-a')).toBe(false);
  expect(groups.some(g => g._nodeId === 'flight-b')).toBe(true);
});


test('list flights isolate accounts and discard old account successes and failures', async () => {
  net.ids = ['account-node']; net.list.mockReset();
  const oldSuccess = Promise.withResolvers(); const oldFailure = Promise.withResolvers();
  let groups = []; const notify = vi.fn();
  const loader = useMultiProjectSessions({
    multiProjectSessionsEnabled:true, managedRootByKeyRef:{current:{}}, multiProjectLoadSeqRef:{current:0},
    multiProjectPendingRef:{current:{}}, setMultiProjectSessionsLoading:vi.fn(), applyPinSnapshot:x=>x,
    notifyNodeLoadFailedRef:{current:notify}, applyPendingToMultiProjectGroups:x=>x,
    setMultiProjectSessionGroups:f=>groups=f(groups),
  });
  net.user = {id:'old', username:'old'};
  net.list.mockReturnValueOnce(oldSuccess.promise).mockResolvedValueOnce([{rootId:'r',items:[{key:'new'}],pinnedItems:[]}]);
  const a = loader.loadMultiProjectSessionGroups(); await flush();
  net.user = {id:'new', username:'new'};
  await loader.loadMultiProjectSessionGroups();
  oldSuccess.resolve([{rootId:'r',items:[{key:'old'}],pinnedItems:[]}]); await a;
  expect(net.list).toHaveBeenCalledTimes(2);
  expect(groups[0].sessions[0].key).toBe('new');
  net.user = {id:'old', username:'old'}; net.list.mockReturnValueOnce(oldFailure.promise);
  const failed = loader.loadMultiProjectSessionGroups(); await flush();
  net.user = {id:'new', username:'new'}; oldFailure.reject(new Error('old account failed')); await failed;
  expect(notify).not.toHaveBeenCalled(); expect(groups[0].sessions[0].key).toBe('new'); net.user = null;
});

test('an unknown targeted node falls back to all known nodes', async () => {
  net.ids = ['fallback-a', 'fallback-b']; net.list.mockReset().mockResolvedValue([]);
  const loader = useMultiProjectSessions({
    multiProjectSessionsEnabled:true, managedRootByKeyRef:{current:{}}, multiProjectLoadSeqRef:{current:0},
    multiProjectPendingRef:{current:{}}, setMultiProjectSessionsLoading:vi.fn(), applyPinSnapshot:x=>x,
    notifyNodeLoadFailedRef:{current:vi.fn()}, applyPendingToMultiProjectGroups:x=>x, setMultiProjectSessionGroups:vi.fn(),
  });
  await loader.loadMultiProjectSessionGroups('missing-node', true);
  expect(net.list.mock.calls.map(([,node]) => node).sort()).toEqual(['fallback-a', 'fallback-b']);
});
