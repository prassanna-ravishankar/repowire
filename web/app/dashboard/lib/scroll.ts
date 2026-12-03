// Following the newest message. On a wide screen a thread scrolls inside the
// app; below `md` the app's layout scrolls the page instead, with the
// composer at its foot, above the bottom nav.

/** The page, where it scrolls (a phone's layout). */
export function scrollingPage(): Element | null {
  const el = document.scrollingElement;
  return el && el.scrollHeight > el.clientHeight ? el : null;
}

/** How far a scroller is from its end. */
export function gapToEnd(el: Element): number {
  return el.scrollHeight - el.scrollTop - el.clientHeight;
}

/** The page to its end where it scrolls, so the newest message sits just
 *  above the composer rather than under it. */
export function pageToEnd() {
  const p = scrollingPage();
  if (p) p.scrollTop = p.scrollHeight;
}
