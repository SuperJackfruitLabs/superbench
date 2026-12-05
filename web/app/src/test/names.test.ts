import { expect, test } from 'vitest';
import { benchName, hostInSentence, isGenerated, shortId } from '../lib/names';

const CP = 'cp_9c6d428f1ededa602dab9ad239a2350724a4671dd189be7600ebffc083875605';

const HEX32 = '0123456789abcdef0123456789abcdef';

// Generated: a prefix of at most four characters (or none) and 32 or more hex digits, one a letter.
test('TestGeneratedIds', () => {
  for (const k of [CP, HEX32, `ws-${HEX32}`, `cp_${HEX32.toUpperCase()}`]) expect(isGenerated(k)).toBe(true);
  for (const k of ['pilot-1', 'claude-sbm2-spike', 'b1', 'cp_ab12', 'agent:writer', 'cp_0123456789abcdeg']) expect(isGenerated(k)).toBe(false);
});

// Keys a person may well have chosen stay titles: a word before the hex, too few hex digits, or a number.
test('TestGeneratedIdEdges', () => {
  for (const k of [
    'release-0123456789abcdef', `release-${HEX32}`, 'deadbeefdeadbeef', 'cp_0123456789abcdef',
    'pr-1733400000000000', '1733400000000000', '1'.repeat(40), `cp_${'7'.repeat(64)}`,
  ]) expect(isGenerated(k), k).toBe(false);
});

test('TestShortIdKeepsBothEnds', () => {
  expect(shortId(CP)).toBe('cp_9c6d42…3875605');
  expect(shortId(HEX32)).toBe('012345…9abcdef');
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

// Many repositories: the first three name the bench, the rest are counted.
test('TestBenchNameCapsRepositories', () => {
  expect(benchName(CP, ['api', 'docs', 'web']).title).toBe('api, docs, web');
  expect(benchName(CP, ['api', 'cli', 'docs', 'lib', 'web']).title).toBe('api, cli, docs +2');
});

test('TestHostInSentence', () => {
  expect(`Benches on ${hostInSentence('This host')}`).toBe('Benches on this host');
  expect(`Benches on ${hostInSentence('east-box')}`).toBe('Benches on east-box');
});
