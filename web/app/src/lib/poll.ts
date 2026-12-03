// Polling (plan ruling 6): every `every` ms while the tab is visible, and
// nothing while it is hidden. The first run is immediate; becoming visible
// again runs at once and restarts the clock.
export function poll(run: () => unknown, every = 10_000, doc: Document = document): () => void {
  let timer: ReturnType<typeof setInterval> | undefined;
  const start = () => {
    if (timer === undefined) timer = setInterval(() => void run(), every);
  };
  const stop = () => {
    if (timer !== undefined) clearInterval(timer);
    timer = undefined;
  };
  const visible = () => doc.visibilityState !== 'hidden';
  const change = () => {
    if (visible()) {
      void run();
      start();
    } else stop();
  };
  doc.addEventListener('visibilitychange', change);
  void run();
  if (visible()) start();
  return () => {
    stop();
    doc.removeEventListener('visibilitychange', change);
  };
}
