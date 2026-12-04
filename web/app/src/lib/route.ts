// The page's URLs (spec section 8): / is the bench list and /k/<key> a bench,
// with its tabs beneath. Files carry /files/<member>/<path>, logs /logs/<run id>.

export const TABS = ['changes', 'timeline', 'files', 'logs', 'terminal'] as const;
export type Tab = (typeof TABS)[number];

export type Route =
  | { name: 'benches' }
  | { name: 'bench'; host: string; key: string; tab: Tab; rest: string[] }
  | { name: 'missing' };

const decode = (part: string) => {
  try {
    return decodeURIComponent(part);
  } catch {
    return part;
  }
};

export function parseRoute(path: string): Route {
  if (path === '/') return { name: 'benches' };
  const m = /^(?:\/h\/([^/]+))?\/k\/([^/]+)(?:\/(changes|timeline|files|logs|terminal)(\/.*)?)?$/.exec(path);
  if (!m) return { name: 'missing' };
  const rest = (m[4] ?? '').split('/').filter(Boolean).map(decode);
  return { name: 'bench', host: m[1] ? decode(m[1]) : '', key: decode(m[2]!), tab: (m[3] as Tab) ?? 'changes', rest };
}

/** The workspace host the current page is on ("" standalone or on the list). */
export function currentHost(path = location.pathname): string {
  const m = /^\/h\/([^/]+)\//.exec(path);
  return m ? decode(m[1]!) : '';
}

/** `/h/<host>` for a workspace host, else "". */
export const hostPrefix = (host: string) => (host ? `/h/${encodeURIComponent(host)}` : '');

/** The URL of a bench tab on the host the page is on; rest parts are each encoded. */
export const benchHref = (key: string, tab: Tab, ...rest: string[]): string => benchHrefOn(currentHost(), key, tab, ...rest);

/** The URL of a bench tab on host ("" standalone). */
export function benchHrefOn(host: string, key: string, tab: Tab, ...rest: string[]): string {
  const tail = rest.filter(Boolean).map(encodeURIComponent).join('/');
  return `${hostPrefix(host)}/k/${encodeURIComponent(key)}/${tab}${tail ? `/${tail}` : ''}`;
}

/** Moves to a page of this app without a reload. */
export function navigate(to: string) {
  if (to !== location.pathname + location.search) history.pushState(null, '', to);
  dispatchEvent(new PopStateEvent('popstate'));
}
