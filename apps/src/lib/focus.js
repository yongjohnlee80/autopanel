// Whoever uses the page by keys, or hears it read, is where the focus is. When a
// change takes that element away the browser leaves them at the page's start, with
// not a word. This puts them back as near as can be.

const spot = (el) => {
  const row = el.closest('li');
  return { el, inside: el.closest('dialog'), list: row?.parentElement, index: row ? [...row.parentElement.children].indexOf(row) : -1 };
};

/** Watches the page until the answer is called. A pointer puts nobody anywhere: after
 *  a click on nothing the focus is left as it is. */
export function keepFocus(root = document) {
  let last = null; // where the focus was
  let page = null; // and where outside a dialog: who leaves one is there again

  const came = (e) => {
    last = spot(e.target);
    if (!last.inside) page = last;
  };
  const pointed = (e) => {
    const has = document.activeElement;
    if (has && has !== document.body && has.contains(e.target)) return; // pressed where the focus is: no focusin will come
    last = null;
    if (!e.target.closest?.('dialog')) page = null;
  };

  function look() {
    if (!last || (document.activeElement && document.activeElement !== document.body)) return;
    const dialogs = [...document.querySelectorAll('dialog[open]')];
    const at = !dialogs.length && last.inside ? page : last;
    if (!at) return;
    const row = at.list?.isConnected ? at.list.children[Math.min(at.index, at.list.children.length - 1)] : null;
    for (const el of [at.el.isConnected ? at.el : null, row?.querySelector('a[href], button:not(:disabled)')]) {
      el?.focus();
      if (el && document.activeElement === el) return;
    }
    // Of two dialogs only the one on top takes it, whichever comes first in the page.
    for (const title of dialogs.length ? dialogs.map((d) => d.querySelector('h1, h2')) : [document.querySelector('main h1')]) {
      if (!title) continue;
      title.tabIndex = -1;
      title.focus({ preventScroll: true });
      if (document.activeElement === title) return;
    }
  }

  const watch = new MutationObserver(look);
  watch.observe(root === document ? document.body : root, { childList: true, subtree: true });
  root.addEventListener('focusin', came);
  root.addEventListener('pointerdown', pointed, true);
  return () => {
    watch.disconnect();
    root.removeEventListener('focusin', came);
    root.removeEventListener('pointerdown', pointed, true);
  };
}
