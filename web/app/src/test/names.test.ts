import { expect, test } from 'vitest';
import { benchName, hostInSentence, isGenerated, shortId } from '../lib/names';

const CP = 'cp_9c6d428f1ededa602dab9ad239a2350724a4671dd189be7600ebffc083875605';

test('TestGeneratedIds', () => {
  expect(isGenerated(CP)).toBe(true);
  expect(isGenerated('0123456789abcdef0123')).toBe(true);
  expect(isGenerated('ws-0123456789abcdef')).toBe(true);
  for (const k of ['pilot-1', 'claude-sbm2-spike', 'b1', 'cp_ab12', 'agent:writer', 'cp_0123456789abcdeg']) expect(isGenerated(k)).toBe(false);
});

test('TestShortIdKeepsBothEnds', () => {
  expect(shortId(CP)).toBe('cp_9c6d42…3875605');
  expect(shortId('0123456789abcdef0123')).toBe('012345…def0123');
  // Anything a person chose is left as it is.
  expect(shortId('claude-sbm2-spike')).toBe('claude-sbm2-spike');
});

// The title rule: a chosen key is the title; a generated key's bench is named by its
// repositories, the shortened key under it; with no repositories, the shortened key.
test('TestBenchNameRule', () => {
  expect(benchName('pilot-1', ['api'])).toEqual({ title: 'pilot-1', subtitle: '' });
  expect(benchName('claude-sbm2-spike', [])).toEqual({ title: 'claude-sbm2-spike', subtitle: '' });
  expect(benchName(CP, ['sandbox'])).toEqual({ title: 'sandbox', subtitle: 'cp_9c6d42…3875605' });
  expect(benchName(CP, ['api', 'web'])).toEqual({ title: 'api, web', subtitle: 'cp_9c6d42…3875605' });
  expect(benchName(CP, [])).toEqual({ title: 'cp_9c6d42…3875605', subtitle: 'cp_9c6d42…3875605' });
  expect(benchName(CP)).toEqual({ title: 'cp_9c6d42…3875605', subtitle: 'cp_9c6d42…3875605' });
});

test('TestHostInSentence', () => {
  expect(`Benches on ${hostInSentence('This host')}`).toBe('Benches on this host');
  expect(`Benches on ${hostInSentence('east-box')}`).toBe('Benches on east-box');
});
