import { useEffect } from "react";

/** Whether a finger here may scroll something inside the app, or belongs to a
 *  native control that needs its own touch handling. */
function ownsPan(target: EventTarget | null): boolean {
  for (let element = target instanceof Element ? target : null; element && element !== document.body; element = element.parentElement) {
    if (element.matches("input, textarea, select")) return true;
    const { overflowX, overflowY } = getComputedStyle(element);
    if (/auto|scroll/.test(overflowY) && element.scrollHeight > element.clientHeight) return true;
    if (/auto|scroll/.test(overflowX) && element.scrollWidth > element.clientWidth) return true;
  }
  return false;
}

/** Keep the page itself still, like an app: iOS otherwise drags or bounces the
 *  whole document when a finger misses a control, even from the Home Screen. */
export function usePinnedPage() {
  useEffect(() => {
    let pinned = false;
    const start = (event: TouchEvent) => { pinned = !ownsPan(event.target); };
    const move = (event: TouchEvent) => { if (pinned && event.cancelable) event.preventDefault(); };
    // Focusing the text box can also scroll the document. Leave it alone while
    // the native keyboard is up: then the browser is keeping the box in view.
    const scrolled = () => {
      const viewport = window.visualViewport;
      if (viewport && viewport.height < window.innerHeight - 80) return;
      if (window.scrollX || window.scrollY) window.scrollTo(0, 0);
    };
    document.addEventListener("touchstart", start, { passive: true, capture: true });
    document.addEventListener("touchmove", move, { passive: false });
    window.addEventListener("scroll", scrolled);
    return () => {
      document.removeEventListener("touchstart", start, { capture: true });
      document.removeEventListener("touchmove", move);
      window.removeEventListener("scroll", scrolled);
    };
  }, []);
}
