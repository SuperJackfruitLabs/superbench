// What a person reads for a bench or a holder. A key someone chose (pilot-1,
// claude-sbm2-spike) is the bench's name. A generated id (cp_ and 64 hex
// digits) is not: the bench is named by what it holds, its repositories, and
// the id is shown shortened in the middle, in full on hover and when copied.
// Nothing is invented: a bench with no repositories keeps its shortened key.

/**
 * A generated id: an optional prefix of one to four letters or digits and _ or - (cp_, ws-), then
 * 32 or more hex digits, at least one of them a letter. A real generated key carries 64. Not
 * generated: a word prefix (release-0123456789abcdef), 16 hex digits, or a number (pr-1733400000000000).
 */
const GENERATED = /^([A-Za-z][A-Za-z0-9]{0,3}[_-])?((?=[0-9]*[a-fA-F])[0-9a-fA-F]{32,})$/;

export const isGenerated = (id: string) => GENERATED.test(id);

/** A generated id shortened in the middle (cp_9c6d42…3875605); any other text as it is. */
export function shortId(id: string): string {
  const m = GENERATED.exec(id);
  if (!m) return id;
  const hex = m[2]!;
  return `${m[1] ?? ''}${hex.slice(0, 6)}…${hex.slice(-7)}`;
}

export interface BenchName {
  /** The page's title: the key a person chose, else the repositories, else the shortened key. */
  title: string;
  /** A generated key, shortened, shown under the title in mono with its copy button; '' for a chosen key. */
  subtitle: string;
}

/** At most this many repositories name a bench; the rest are counted (api, docs, web +2). */
export const TITLE_REPOS = 3;

export function benchName(key: string, repos: readonly string[] = []): BenchName {
  if (!isGenerated(key)) return { title: key, subtitle: '' };
  if (repos.length) {
    const more = repos.length - TITLE_REPOS;
    return { title: repos.slice(0, TITLE_REPOS).join(', ') + (more > 0 ? ` +${more}` : ''), subtitle: shortId(key) };
  }
  return { title: shortId(key), subtitle: shortId(key) };
}

/** A host's label inside a sentence: the local host's "This host" reads "this host" there. */
export const hostInSentence = (label: string) => (label === 'This host' ? 'this host' : label);
