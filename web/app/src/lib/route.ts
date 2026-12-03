// The page's URLs (spec section 8): / is the bench list and /k/<key> a bench,
// with its tabs beneath. Files carry /files/<member>/<path>, logs /logs/<run id>.

export const TABS = ['changes', 'timeline', 'files', 'logs', 'terminal'] as const;
export type Tab = (typeof TABS)[number];

export type Route =
  | { name: 'benches' }
  | { name: 'bench'; key: string; tab: Tab; rest: string[] }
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
  const m = /^\/k\/([^/]+)(?:\/(changes|timeline|files|logs|terminal)(\/.*)?)?$/.exec(path);
  if (!m) return { name: 'missing' };
  const rest = (m[3] ?? '').split('/').filter(Boolean).map(decode);
  return { name: 'bench', key: decode(m[1]!), tab: (m[2] as Tab) ?? 'changes', rest };
}

/** The URL of a bench tab; rest parts are each encoded. */
export function benchHref(key: string, tab: Tab, ...rest: string[]): string {
  const tail = rest.filter(Boolean).map(encodeURIComponent).join('/');
  return `/k/${encodeURIComponent(key)}/${tab}${tail ? `/${tail}` : ''}`;
}

/** Moves to a page of this app without a reload. */
export function navigate(to: string) {
  if (to !== location.pathname + location.search) history.pushState(null, '', to);
  dispatchEvent(new PopStateEvent('popstate'));
}
