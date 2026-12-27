import { describe, expect, it } from 'vitest';
import { planEntries } from '../src/components/task/ProjectPlanRow';

describe('project plan entries', () => {
  it('preserves structured entries and their statuses', () => {
    const entries = [{ title: 'First', status: 'active' }, { title: 'Second' }];
    expect(planEntries(entries, 'old')).toEqual(entries);
  });
  it('retains legacy single-value plans', () => {
    expect(planEntries(undefined, ' Earlier ')).toEqual([{ title: 'Earlier' }]);
    expect(planEntries([], 'Earlier')).toEqual([{ title: 'Earlier' }]);
    expect(planEntries(undefined, '')).toEqual([]);
  });
});
