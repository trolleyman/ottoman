import type { TrackpadMessage, TrackpadMessageTextContext, TrackpadMessageTextEdit } from "./api";

export type TextContext = TrackpadMessageTextContext;
interface Pending { message: TrackpadMessageTextEdit; before: TextContext; after: TextContext; retries?: number }

// A browser may append a selected inline suggestion to the typed prefix. Only
// that exact suffix is safe to replace/rebase; arbitrary desktop changes are not.
function inlineCompletion(expected: TextContext, next: TextContext): boolean {
  if (!next.available || !next.editable || next.protected || next.password ||
    next.fieldId !== expected.fieldId || next.windowStart !== expected.windowStart ||
    next.selectionStart < next.windowStart || next.selectionStart !== expected.selectionStart || next.selectionEnd <= next.selectionStart) return false;
  const prefix = (context: TextContext) => Array.from(context.value).slice(0, context.selectionStart - context.windowStart).join("");
  return next.selectionEnd === next.windowStart + Array.from(next.value).length &&
    expected.selectionEnd === expected.windowStart + Array.from(expected.value).length &&
    prefix(next) === prefix(expected);
}

function replaceCompletion(pending: Pending, next: TextContext): boolean {
  // The next edit must end at the typed prefix (insert, backspace, or prefix
  // replacement). It will also consume the selected generated suffix.
  if (pending.message.selectionOnly || pending.message.end !== pending.before.selectionEnd ||
    pending.before.selectionStart !== next.selectionStart || pending.message.start > next.selectionStart) return false;
  pending.message = { ...pending.message, end: next.selectionEnd };
  pending.before = next;
  return true;
}

/** How long the phone keeps showing its own text while waiting for the
 *  desktop to catch up, before deferring to whatever the desktop shows. */
export const CATCH_UP_MS = 1500;
/** How long a keystroke-driven change is held against desktop snapshots. */
export const LOCAL_HOLD_MS = 1000;

function editableContext(c: TextContext | null | undefined): c is TextContext {
  return !!c && c.available && c.editable && !c.protected && !c.password && !c.terminal;
}
function sameField(a: TextContext, b: TextContext) {
  return a.fieldId === b.fieldId && a.windowStart === b.windowStart;
}

// Phone edits are applied optimistically and sent one at a time, each only
// once the desktop shows the exact text it was computed against (so its
// offsets are valid). The phone never displays a desktop snapshot it knows is
// history - text from before edits that are queued, in flight, or written but
// not yet visible - because showing it made typed letters flicker away and
// back. Anything genuinely new (a focus or privacy change, a different value,
// or the catch-up deadline passing) still replaces the phone's view.
export class RemoteText {
  context: TextContext | null = null;
  view: TextContext | null = null;
  private pending: Pending[] = [];
  private inFlight = false;
  private nextId = 0;
  /** Values the desktop may still report that are older than the view. */
  private history = new Set<string>();
  /** When the phone started waiting for the desktop, while it waits. */
  private waitingSince: number | null = null;
  private timer: ReturnType<typeof setTimeout> | undefined;
  /** A keystroke-driven change the desktop hasn't shown yet (see expectLocal). */
  private local: { until: number } | null = null;

  constructor(
    private send: (message: TrackpadMessage) => void,
    private onChange: (view: TextContext | null) => void = () => {},
    private now: () => number = () => Date.now(),
    private schedule: (fn: () => void, ms: number) => ReturnType<typeof setTimeout> = (fn, ms) => setTimeout(fn, ms),
  ) {}

  /** For fields driven by keystrokes rather than accessible edits: show
   *  `view` now and hold it while the keys play out - the desktop passes
   *  through intermediate carets and selections on the way, and reflecting
   *  those reset the phone's selection under the user's finger. Released when
   *  the desktop shows exactly this, or LOCAL_HOLD_MS after the last change. */
  expectLocal(view: TextContext) {
    this.view = view;
    const until = this.now() + LOCAL_HOLD_MS;
    this.local = { until };
    this.schedule(() => {
      if (this.local?.until !== until) return;
      this.local = null;
      if (this.context) this.view = this.context;
      this.onChange(this.view);
    }, LOCAL_HOLD_MS);
  }

  /** Stop holding: a key with an effect the phone can't predict was sent. */
  releaseLocal() { this.local = null; }

  /** Whether a keystroke-driven change is still being held. */
  get holding() { return this.local !== null; }

  clear() {
    clearTimeout(this.timer);
    this.local = null;
    this.context = null; this.view = null; this.pending = []; this.inFlight = false;
    this.history.clear(); this.waitingSince = null;
  }

  /** Give up on everything local and show the desktop as it is. */
  private resync(next: TextContext) {
    clearTimeout(this.timer);
    this.pending = []; this.inFlight = false; this.history.clear(); this.waitingSince = null;
    this.context = next;
    this.view = next;
  }

  private settled() {
    return !this.pending.length && !this.inFlight && this.history.size === 0;
  }

  private wait() {
    if (this.waitingSince === null) this.waitingSince = this.now();
    clearTimeout(this.timer);
    this.timer = this.schedule(() => {
      if (this.waitingSince === null || !this.context) return;
      if (this.now() - this.waitingSince >= CATCH_UP_MS) {
        this.resync(this.context);
        this.onChange(this.view);
      }
    }, CATCH_UP_MS);
  }

  /** Send the head edit once the desktop shows the text it was made against. */
  private pump() {
    const head = this.pending[0];
    if (this.inFlight) return;
    if (!head) {
      if (this.history.size) this.wait();
      return;
    }
    const ctx = this.context;
    if (!editableContext(ctx) || !sameField(ctx, head.before)) { if (ctx) this.resync(ctx); return; }
    if (ctx.value !== head.before.value) { this.wait(); return; }
    this.waitingSince = null;
    clearTimeout(this.timer);
    head.message.baseRevision = ctx.revision;
    this.inFlight = true;
    this.send(head.message);
  }

  receive(next: TextContext) {
    if (this.local && !next.requestId) {
      const view = this.view, ctx = this.context;
      if (view && ctx && next.fieldId === ctx.fieldId && next.windowStart === ctx.windowStart &&
        next.available && !next.protected && !next.password) {
        this.context = next;
        if (next.value === view.value && next.selectionStart === view.selectionStart && next.selectionEnd === view.selectionEnd) {
          this.local = null;
          this.view = next;
          return;
        }
        if (this.now() < this.local.until) return; // keys still playing out
      }
      this.local = null;
    }
    const first = this.pending[0];
    if (first && this.inFlight && next.requestId === first.message.requestId) {
      this.inFlight = false;
      // A selection reaching the end of the text has the same shape as an
      // inline suggestion; only typed text can produce one.
      const completed = !first.message.selectionOnly && inlineCompletion(first.after, next);
      // A suggestion can arrive after the previous acknowledgment but before
      // this edit is applied. Retry only an untouched typed prefix at a newer
      // revision; a real external edit, focus change or privacy change stops it.
      if (next.rejected && !completed && next.revision !== first.message.baseRevision &&
        inlineCompletion(first.before, next) && replaceCompletion(first, next)) {
        this.context = next;
        first.message.requestId = ++this.nextId;
        this.pump();
        return;
      }
      if (next.rejected && !completed && editableContext(next) && sameField(next, first.before)) {
        if (next.stale && (first.retries ?? 0) < 8) {
          // Not applied, only out of date (usually a late caret update bumped
          // the revision): resend once the desktop shows the base text.
          first.retries = (first.retries ?? 0) + 1;
          first.message.requestId = ++this.nextId;
          this.context = next;
          this.history.add(next.value);
          this.pump();
          return;
        }
        if (next.applied) {
          // Written but not visible yet. Keep the typed text; whatever the
          // desktop shows until it catches up is history.
          this.pending.shift();
          this.history.add(first.before.value);
          if (next.value !== first.after.value) this.history.add(next.value);
          this.context = next;
          this.pump();
          return;
        }
      }
      this.pending.shift();
      if ((!completed && (next.rejected || next.value !== first.after.value)) ||
        !this.context || !sameField(next, this.context) || !editableContext(next)) {
        this.resync(next);
        return;
      }
      if (completed && this.pending.length && !replaceCompletion(this.pending[0], next)) {
        this.resync(next);
        return;
      }
      this.context = next;
      this.history.clear();
      if (this.pending.length) this.pump();
      else { this.waitingSince = null; clearTimeout(this.timer); this.view = next; }
      return;
    }
    // A notification while local edits are outstanding: track the desktop's
    // revision, but only show it if it is genuinely new. Focus and privacy
    // changes still take effect immediately.
    if (!this.settled() && this.context && !next.requestId && editableContext(next) && sameField(next, this.context)) {
      this.context = next;
      const expected = this.pending.length ? null : this.view;
      if (expected && next.value === expected.value &&
        (next.selectionStart !== expected.selectionStart || next.selectionEnd !== expected.selectionEnd) &&
        this.waitingSince !== null && this.now() - this.waitingSince < CATCH_UP_MS) {
        return; // the text has landed; its caret is still on the way
      }
      if (expected && next.value === expected.value) {
        // Caught up with everything the phone sent.
        this.history.clear();
        this.waitingSince = null;
        clearTimeout(this.timer);
        this.view = next;
        return;
      }
      if (this.history.has(next.value) || this.pending.some((p) => p.before.value === next.value || p.after.value === next.value) ||
        (this.inFlight && this.pending[0]?.after.value === next.value)) {
        this.pump();
        return; // history, or an in-flight edit landing: keep the phone's text
      }
      if (this.pending.length && !this.inFlight && next.value !== this.pending[0].before.value && this.waitingSince !== null &&
        this.now() - this.waitingSince < CATCH_UP_MS) {
        return; // still converging; the deadline resolves anything stuck
      }
      if (this.inFlight) return; // its acknowledgment decides
      this.resync(next);
      return;
    }
    this.resync(next);
  }

  replace(start: number, end: number, text: string, selectionOnly = false) {
    const view = this.view;
    if (!view?.available || !view.editable || view.terminal || view.protected || view.password) return false;
    const chars = Array.from(view.value);
    const low = start - view.windowStart, high = end - view.windowStart;
    if (low < 0 || high < low || high > chars.length) return false;
    const value = selectionOnly ? view.value : chars.slice(0, low).join("") + text + chars.slice(high).join("");
    const caret = start + Array.from(text).length;
    this.view = { ...view, value, selectionStart: selectionOnly ? start : caret, selectionEnd: selectionOnly ? end : caret };
    const message: TrackpadMessageTextEdit = {
      type: "textedit", fieldId: view.fieldId, baseRevision: this.context!.revision,
      start, end, text, requestId: ++this.nextId, selectionOnly,
    };
    // Dragging a selection handle reports every intermediate range. Only the
    // latest matters: replace a queued (not yet sent) selection-only update
    // rather than making the desktop replay each one a round trip at a time.
    const last = this.pending.at(-1);
    const lastQueued = last && !(this.inFlight && this.pending.length === 1);
    if (selectionOnly && lastQueued && last.message.selectionOnly) {
      this.pending[this.pending.length - 1] = { message, before: last.before, after: this.view };
      return true;
    }
    // Typing while the desktop is busy: fold an edit that lies within the
    // text a queued (unsent) edit inserts into that edit, so a slow app gets
    // one round trip for the whole burst instead of one per letter.
    if (!selectionOnly && lastQueued && !last.message.selectionOnly) {
      const m = last.message;
      const insertedEnd = m.start + Array.from(m.text).length;
      if (start >= m.start && end <= insertedEnd) {
        const inserted = Array.from(m.text);
        const text2 = inserted.slice(0, start - m.start).join("") + text + inserted.slice(end - m.start).join("");
        this.pending[this.pending.length - 1] = { message: { ...m, text: text2 }, before: last.before, after: this.view };
        return true;
      }
    }
    this.pending.push({ message, before: view, after: this.view });
    this.pump();
    return true;
  }
}

export function codePointOffset(text: string, utf16Offset: number) {
  return Array.from(text.slice(0, utf16Offset)).length;
}
export function utf16Offset(text: string, codePoints: number) {
  return Array.from(text).slice(0, Math.max(0, codePoints)).join("").length;
}

// Wire offsets remain code points; a Backspace should remove the complete
// user-perceived character, including combining marks and joined emoji.
export function previousCharacterOffset(value: string, caret: number): number {
  const prefix = Array.from(value).slice(0, caret).join("");
  let boundary = 0;
  for (const part of new Intl.Segmenter(undefined, { granularity: "grapheme" }).segment(prefix)) boundary = part.index;
  return codePointOffset(prefix, boundary);
}

// Never mask by reading the protected value. Only explicit count metadata may
// control the mask; a fixed mask denotes password fields with unknown length.
export function textPreview(context: TextContext | null, fallback: string): string {
  if (context?.password) {
    const count = context.maskedLength;
    return "•".repeat(typeof count === "number" && Number.isFinite(count) && count >= 0
      ? Math.min(4096, Math.floor(count)) : 8);
  }
  if (context?.protected) return "";
  return context?.available ? context.value : fallback;
}

// Explain connection state without exposing field contents, names or errors.
export function textMirroringStatus(connected: boolean, context: TextContext | null): string {
  if (!connected) return "Desktop text: disconnected";
  if (!context) return "Desktop text: waiting for the agent";
  if (context.password) return "Desktop text: password field (contents hidden)";
  if (context.protected) return "Desktop text: access unavailable or screen locked";
  if (context.available) return "Desktop text: connected";
  return "Desktop text: no accessible text field detected";
}
