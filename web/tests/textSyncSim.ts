// Deterministic simulation of phone text mirroring, end to end: the phone's
// RemoteText model, a lossless ordered network with jittery latency, the
// agent's session loop (40ms polling, revision bumps on any change, one edit
// at a time with a 400ms settle wait - mirroring internal/textcontext/
// session.go), and a desktop app whose accessibility view lags its real text
// (text first, caret later, occasionally very late).
//
// Run directly for a report:  bun tests/textSyncSim.ts
import type { TrackpadMessage, TrackpadMessageTextContext, TrackpadMessageTextEdit } from "../src/api";

type Ctx = TrackpadMessageTextContext;
export interface PhoneModel {
  view: Ctx | null;
  receive(next: Ctx): void;
  replace(start: number, end: number, text: string, selectionOnly?: boolean): boolean;
}
export type PhoneFactory = (
  send: (m: TrackpadMessage) => void,
  onChange: (v: Ctx | null) => void,
  now: () => number,
  schedule: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>,
) => PhoneModel;

export interface SimOptions {
  seed: number;
  text: string;
  /** Instead of typing `text`, start from it and drag selections over it. */
  selection?: boolean;
  /** Probability an app write takes 300-700ms to become visible. */
  slowWrites: number;
  /** Probability the caret is published separately, after the text. */
  lateCaret: number;
  typingMs: [number, number];
  latencyMs: [number, number];
}

export interface SimResult {
  /** Times the phone field showed fewer typed characters than just before. */
  flickers: number;
  /** Distinct moments the phone showed text that wasn't a prefix of what was typed. */
  wrongText: number;
  /** Moments the phone showed a selection other than the one last made. */
  selectionJumps: number;
  phoneFinal: string;
  desktopFinal: string;
  editsSent: number;
}

function rng(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

export function simulate(factory: PhoneFactory, o: SimOptions): SimResult {
  const rand = rng(o.seed);
  const between = ([a, b]: [number, number]) => a + rand() * (b - a);
  let now = 0;
  let seq = 0;
  const queue: { at: number; seq: number; fn: () => void }[] = [];
  const at = (t: number, fn: () => void) => { queue.push({ at: t, seq: seq++, fn }); return seq as unknown as ReturnType<typeof setTimeout>; };

  // --- desktop app ---
  const startText = o.selection ? o.text : "";
  const truth = { value: startText, caret: 0, anchor: 0 };
  const visible = { value: startText, caret: 0, anchor: 0 };
  let visibleAt = 0; // visibility updates stay in order
  const write = (e: TrackpadMessageTextEdit) => {
    const chars = Array.from(truth.value);
    if (e.selectionOnly) { truth.anchor = e.start; truth.caret = e.end; } else {
      truth.value = chars.slice(0, e.start).join("") + e.text + chars.slice(e.end).join("");
      truth.caret = truth.anchor = e.start + Array.from(e.text).length;
    }
    const value = truth.value, caret = truth.caret, anchor = truth.anchor;
    const lag = rand() < o.slowWrites ? between([300, 700]) : between([5, 60]);
    visibleAt = Math.max(visibleAt, now + lag);
    const late = rand() < o.lateCaret;
    at(visibleAt, () => { visible.value = value; if (!late) { visible.caret = caret; visible.anchor = anchor; } });
    if (late) at(visibleAt + between([20, 90]), () => { visible.caret = caret; visible.anchor = anchor; });
  };

  // --- network (ordered per direction) ---
  let toAgentAt = 0, toPhoneAt = 0;
  const toAgent = (fn: () => void) => { toAgentAt = Math.max(toAgentAt, now + between(o.latencyMs)); at(toAgentAt, fn); };
  const toPhone = (fn: () => void) => { toPhoneAt = Math.max(toPhoneAt, now + between(o.latencyMs)); at(toPhoneAt, fn); };

  // --- agent session (single goroutine) ---
  let revision = 1;
  let previous = { value: startText, caret: 0, anchor: 0 };
  let busyUntil = 0;
  const inbox: TrackpadMessageTextEdit[] = [];
  const snapshot = (extra: Partial<Ctx> = {}): Ctx => ({
    type: "textcontext", fieldId: "f", revision, value: previous.value,
    selectionStart: Math.min(previous.anchor, previous.caret), selectionEnd: Math.max(previous.anchor, previous.caret),
    windowStart: 0, available: true, editable: true, multiline: false, protected: false, password: false, ...extra,
  });
  const publish = (read: { value: string; caret: number; anchor: number }, force: boolean, extra: Partial<Ctx> = {}) => {
    const changed = read.value !== previous.value || read.caret !== previous.caret || read.anchor !== previous.anchor;
    if (changed) revision++;
    previous = { ...read };
    if (changed || force) { const msg = snapshot(extra); toPhone(() => phone.receive(msg)); }
  };
  const handleEdit = (e: TrackpadMessageTextEdit) => {
    publish({ ...visible }, false);
    const len = Array.from(previous.value).length;
    const invalid = e.start < 0 || e.end < e.start || e.end > len;
    const stale = !invalid && e.baseRevision !== revision;
    if (invalid || stale) { publish({ ...visible }, true, { requestId: e.requestId, rejected: true, ...(stale ? { stale: true } : {}) }); return; }
    const typedCaret = e.start + Array.from(e.text).length;
    const want = e.selectionOnly
      ? { value: previous.value, caret: e.end, anchor: e.start }
      : { value: Array.from(previous.value).slice(0, e.start).join("") + e.text + Array.from(previous.value).slice(e.end).join(""), caret: typedCaret, anchor: typedCaret };
    write(e);
    const deadline = now + 400;
    const poll = () => {
      if (visible.value === want.value && visible.caret === want.caret && visible.anchor === want.anchor) {
        busyUntil = now; publish({ ...visible }, true, { requestId: e.requestId }); drain(); return;
      }
      if (now >= deadline) {
        busyUntil = now; publish({ ...visible }, true, { requestId: e.requestId, rejected: true, applied: true }); drain(); return;
      }
      busyUntil = now + 10; at(now + 10, poll);
    };
    busyUntil = now + 1;
    poll();
  };
  const drain = () => { if (now >= busyUntil && inbox.length) handleEdit(inbox.shift()!); };
  const tick = () => { if (now >= busyUntil) { publish({ ...visible }, false); drain(); } at(now + 40, tick); };

  // --- phone ---
  let sent = 0;
  const shown: string[] = [];
  const record = () => { const v = phone.view?.value; if (v !== undefined && shown.at(-1) !== v) shown.push(v); };
  const phone = factory(
    (m) => { if (m.type === "textedit") { sent++; const copy = { ...m }; toAgent(() => { inbox.push(copy); drain(); }); } },
    () => record(),
    () => now,
    (fn, ms) => at(now + ms, () => { fn(); record(); }),
  );
  const initial = snapshot();
  phone.receive(initial);
  at(40, tick);

  let t = 200;
  let wanted: { start: number; end: number; since: number } | null = null;
  let selectionJumps = 0;
  const checkSelection = () => {
    const v = phone.view;
    if (!wanted || !v || now < wanted.since) return;
    if (v.selectionStart !== wanted.start || v.selectionEnd !== wanted.end) selectionJumps++;
  };
  if (o.selection) {
    // Drag the start handle back and forth, select all, then type over it.
    const len = Array.from(o.text).length;
    const steps: [number, number][] = [];
    for (let a = len - 1; a >= 5; a -= 2) steps.push([a, len]);
    for (let a = 5; a <= len - 8; a += 3) steps.push([a, len]);
    steps.push([0, len]);
    for (const [a, b] of steps) {
      t += between([12, 40]);
      at(t, () => { phone.replace(a, b, "", true); wanted = { start: a, end: b, since: now }; record(); });
    }
    for (const ch of Array.from("new")) {
      t += between(o.typingMs);
      at(t, () => {
        const v = phone.view!;
        phone.replace(v.selectionStart, v.selectionEnd, ch);
        const c = phone.view!.selectionEnd;
        wanted = { start: c, end: c, since: now };
        record();
      });
    }
  } else {
    for (const ch of Array.from(o.text)) {
      t += between(o.typingMs);
      at(t, () => {
        const v = phone.view!;
        phone.replace(v.selectionEnd, v.selectionEnd, ch);
        record();
      });
    }
  }
  const end = t + 20000;
  while (queue.length) {
    queue.sort((a, b) => a.at - b.at || a.seq - b.seq);
    const next = queue.shift()!;
    if (next.at > end) break;
    now = next.at;
    next.fn();
    record();
    checkSelection();
  }

  let flickers = 0, wrongText = 0;
  const target = o.selection ? "new" : o.text;
  for (let i = 1; i < shown.length; i++) {
    if (o.selection) {
      // Allowed: the original text, then a prefix of "new" replacing it.
      if (shown[i] !== o.text && !target.startsWith(shown[i])) wrongText++;
      if (target.startsWith(shown[i - 1]) && shown[i] === o.text) flickers++;
      continue;
    }
    if (Array.from(shown[i]).length < Array.from(shown[i - 1]).length) flickers++;
    if (!o.text.startsWith(shown[i])) wrongText++;
  }
  return { flickers, wrongText, selectionJumps, phoneFinal: phone.view?.value ?? "", desktopFinal: truth.value, editsSent: sent };
}

export const scenarios: Record<string, Omit<SimOptions, "seed">> = {
  "fast typing, responsive app": { text: "the quick brown fox jumps over the lazy dog", slowWrites: 0, lateCaret: 0, typingMs: [60, 120], latencyMs: [10, 40] },
  "late caret updates": { text: "the quick brown fox jumps over the lazy dog", slowWrites: 0, lateCaret: 0.6, typingMs: [60, 140], latencyMs: [10, 50] },
  "occasionally slow app": { text: "the quick brown fox jumps over the lazy dog", slowWrites: 0.15, lateCaret: 0.4, typingMs: [70, 160], latencyMs: [15, 60] },
  "selection drag, select all, type over": { text: "hello world, this is a selection test", selection: true, slowWrites: 0.1, lateCaret: 0.5, typingMs: [70, 160], latencyMs: [15, 60] },
};

if (import.meta.main) {
  const { RemoteText } = await import("../src/remoteText");
  const current: PhoneFactory = (send, onChange, now, schedule) => new RemoteText(send, onChange, now, schedule);
  const factories: [string, PhoneFactory][] = [["current", current]];
  try {
    // The previous model, extracted by `git show <rev>:web/src/remoteText.ts > /tmp/remoteText.before.ts`.
    const path = process.env.BEFORE;
    if (path) {
      const { RemoteText: Before } = (await import(path)) as { RemoteText: new (send: (m: TrackpadMessage) => void) => PhoneModel };
      factories.unshift(["before", (send) => new Before(send)]);
    }
  } catch (e) { console.error(e); }
  for (const [name, options] of Object.entries(scenarios)) {
    console.log(`\n${name}`);
    for (const [label, factory] of factories) {
      let flickers = 0, wrong = 0, lost = 0, edits = 0, jumps = 0;
      const want = options.selection ? "new" : options.text;
      for (let seed = 1; seed <= 50; seed++) {
        const r = simulate(factory, { ...options, seed });
        flickers += r.flickers; wrong += r.wrongText; edits += r.editsSent; jumps += r.selectionJumps;
        if (r.phoneFinal !== want || r.desktopFinal !== want) lost++;
      }
      console.log(`  ${label.padEnd(8)} flickers=${flickers}  wrong-text=${wrong}  selection-jumps=${jumps}  runs-ending-wrong=${lost}/50  edits=${edits}`);
    }
  }
}
