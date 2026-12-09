/** A selection as the desktop holds it: the anchor stays put while
 *  Shift+Arrow moves the focus. */
export type Selection = { anchor: number; focus: number };
export type Key = { key: "ArrowLeft" | "ArrowRight"; shift: boolean };

/** Keystrokes that turn the desktop's selection `current` into [start, end] in
 *  a field that only accepts keyboard input (no editable accessibility text).
 *
 *  When the anchor already sits at one end of the target - dragging one
 *  handle of a selection - only the focus moves, by the difference. Otherwise
 *  the selection is collapsed toward the new anchor and rebuilt from there;
 *  `anchorAtEnd` anchors at `end` (the start handle is the one moving).
 *  `steps(a, b)` counts arrow presses (grapheme clusters) between offsets. */
export function planSelection(current: Selection, start: number, end: number,
  steps: (a: number, b: number) => number, anchorAtEnd = false): { keys: Key[]; next: Selection } {
  const keys: Key[] = [];
  const walk = (from: number, to: number, shift: boolean) => {
    for (let i = 0; i < steps(from, to); i++) keys.push({ key: to < from ? "ArrowLeft" : "ArrowRight", shift });
  };
  if (current.anchor === start) {
    walk(current.focus, end, true);
    return { keys, next: { anchor: start, focus: end } };
  }
  if (current.anchor === end && start !== end) {
    walk(current.focus, start, true);
    return { keys, next: { anchor: end, focus: start } };
  }
  const anchor = anchorAtEnd ? end : start, focus = anchorAtEnd ? start : end;
  let caret = current.focus;
  if (current.anchor !== current.focus) {
    // An unshifted arrow collapses a selection to that side without moving.
    const lo = Math.min(current.anchor, current.focus), hi = Math.max(current.anchor, current.focus);
    if (Math.abs(anchor - hi) <= Math.abs(anchor - lo)) { keys.push({ key: "ArrowRight", shift: false }); caret = hi; }
    else { keys.push({ key: "ArrowLeft", shift: false }); caret = lo; }
  }
  walk(caret, anchor, false);
  walk(anchor, focus, true);
  return { keys, next: { anchor, focus } };
}
