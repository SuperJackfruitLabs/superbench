// What a person reads for a bench or a holder. A key someone chose (pilot-1,
// claude-sbm2-spike) is the bench's name. A generated id (cp_ and 64 hex
// digits) is not: the bench is named by what it holds, its repositories, and
// the id is shown shortened in the middle, in full on hover and when copied.
// Nothing is invented: a bench with no repositories keeps its shortened key.

/** A generated id: an optional short prefix (cp_, ws-) and 16 or more hex digits. */
const GENERATED = /^([A-Za-z][A-Za-z0-9]{0,15}[_-])?([0-9a-fA-F]{16,})$/;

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

export function benchName(key: string, repos: readonly string[] = []): BenchName {
  if (!isGenerated(key)) return { title: key, subtitle: '' };
  if (repos.length) return { title: repos.join(', '), subtitle: shortId(key) };
  return { title: shortId(key), subtitle: shortId(key) };
}

/** A host's label inside a sentence: the local host's "This host" reads "this host" there. */
export const hostInSentence = (label: string) => (label === 'This host' ? 'this host' : label);
