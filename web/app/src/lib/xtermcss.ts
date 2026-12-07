// xterm's DOM renderer writes its theme (colours, font, the 256-colour
// classes) and its cell sizes into <style> elements inside the terminal. The
// page's Content-Security-Policy (style-src 'self') does not apply those. The
// same rules are copied into constructed style sheets: the CSSOM, which the
// policy allows. xterm builds them from this page's options and from colours
// (parsed as colours, never as CSS) that output may set by escape sequence.
export function adoptXtermStyles(root: HTMLElement, doc: Document = document): () => void {
  if (!('adoptedStyleSheets' in doc) || typeof CSSStyleSheet === 'undefined' || !('replaceSync' in CSSStyleSheet.prototype)) return () => {};
  const sheets = new Map<HTMLStyleElement, { sheet: CSSStyleSheet; text: string }>();
  const sync = () => {
    for (const el of root.querySelectorAll('style')) {
      const text = el.textContent ?? '';
      let s = sheets.get(el);
      if (!s) {
        s = { sheet: new CSSStyleSheet(), text: '' };
        sheets.set(el, s);
        doc.adoptedStyleSheets = [...doc.adoptedStyleSheets, s.sheet];
      }
      if (s.text !== text) {
        s.sheet.replaceSync(text);
        s.text = text;
      }
    }
  };
  const seen = new MutationObserver(sync);
  seen.observe(root, { subtree: true, childList: true, characterData: true });
  sync();
  return () => {
    seen.disconnect();
    const ours = new Set([...sheets.values()].map((s) => s.sheet));
    doc.adoptedStyleSheets = doc.adoptedStyleSheets.filter((s) => !ours.has(s));
  };
}
