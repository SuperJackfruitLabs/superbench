// What every page shares: who is signed in, and whether the last data call
// said "no access" (a 404) or "signed out" (a 401 with its sign-in path).
export const session = $state({
  principal: '', noAccess: false, signIn: '',
  /** The workspace's host names once the list has shown a workspace front; null standalone. */
  hosts: null as string[] | null,
  /** The host the list is filtered to; '' is every host. */
  picked: '',
  /** Learned from the first list reply: a standalone front is never asked for the merged list again. */
  standalone: false,
  /** Hosts that answered the totals call with no access: not asked again this session. */
  noTotals: [] as string[],
  /** The open bench page's title once its inventory row is read (lib/names.ts); '' until then. */
  benchTitle: '',
  /** Each listed bench's repositories, by host and key (repoKey), so a bench page opened from the
   * list is titled from its first paint. */
  repos: {} as Record<string, string[]>,
});

export const repoKey = (host: string, key: string) => `${host}\u0000${key}`;
