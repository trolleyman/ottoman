import { useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { ArrowLeft, Check, Monitor as MonitorIcon, Plus, RotateCcw, ScanLine, Star, Trash2, X } from "lucide-react";
import type { Layout, LayoutAudio, LayoutMonitor, Monitor } from "./api";
import { MiniLayoutPreview } from "./MiniLayoutPreview";
import { useStore } from "./store";
import {
  arrangementProblem, boundsOf, monitorKey, newLayoutMonitor, normalized, ratesFor, rectOf,
  resolutionsOf, scalesFor, settleOnDrop, snapWhileDragging, type Rect,
} from "./layoutGeometry";
import { computeUniformScale, formatScalePercent } from "./utils";

type Draft = { name: string; emoji: string; aliases: string[]; monitors: LayoutMonitor[]; audio: LayoutAudio };
/** An empty name leaves the sound alone. */
const NO_AUDIO: LayoutAudio = { name: "", description: "" };
type Status = { kind: "ok" | "warn" | "info"; text: string } | null;

function draftOf(layout: Layout): Draft {
  return { name: layout.name, emoji: layout.emoji ?? "", aliases: [...(layout.aliases ?? [])], monitors: layout.monitors.map((m) => ({ ...m })), audio: layout.audio ? { name: layout.audio.name, description: layout.audio.description } : NO_AUDIO };
}
function sameDraft(a: Draft, b: Draft) {
  return JSON.stringify(a) === JSON.stringify(b);
}
function useWide(query = "(min-width: 900px)") {
  const [wide, setWide] = useState(() => typeof matchMedia !== "undefined" && matchMedia(query).matches);
  useEffect(() => {
    const q = matchMedia(query);
    const change = () => setWide(q.matches);
    q.addEventListener("change", change);
    return () => q.removeEventListener("change", change);
  }, [query]);
  return wide;
}
function formatRate(rate: number) {
  return `${rate.toFixed(rate % 1 === 0 ? 0 : 2)} Hz`;
}

/** Layout list + editor. Side by side on wide screens; on a phone the list
 *  and the editor are separate screens. */
export function LayoutManager() {
  const layouts = useStore((s) => s.layouts);
  const currentLayout = useStore((s) => s.currentLayout);
  const pendingLayout = useStore((s) => s.pendingLayout);
  const loading = useStore((s) => s.layoutsLoading);
  const error = useStore((s) => s.layoutsError);
  const saveCurrentLayout = useStore((s) => s.saveCurrentLayout);
  const wide = useWide();
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [dirty, setDirty] = useState(false);
  const [newName, setNewName] = useState("");
  const [creating, setCreating] = useState(false);

  const fallbackId = currentLayout && layouts.some((l) => l.id === currentLayout) ? currentLayout : layouts[0]?.id ?? null;
  const activeId = selectedId && layouts.some((l) => l.id === selectedId) ? selectedId : wide ? fallbackId : null;
  const active = layouts.find((l) => l.id === activeId) ?? null;
  const thumbScale = computeUniformScale(layouts, 64, 36);

  const choose = (id: string | null) => {
    if (id === activeId) return;
    if (dirty && !confirm("Discard unsaved changes to this layout?")) return;
    setDirty(false);
    setSelectedId(id);
  };
  const create = async () => {
    const name = newName.trim();
    if (!name) return;
    setCreating(true);
    try {
      await saveCurrentLayout(name, "");
      setNewName("");
    } finally { setCreating(false); }
  };

  const showList = wide || !active;
  return (
    <div className="layout-manager">
      {showList && (
        <aside className="layout-list" aria-label="Layouts">
          <h2>Layouts</h2>
          <form className="layout-new" onSubmit={(e) => { e.preventDefault(); void create(); }}>
            <input aria-label="New layout name" placeholder="New layout from current screens" value={newName} onChange={(e) => setNewName(e.target.value)} />
            <button type="submit" disabled={!newName.trim() || creating} aria-label="Save current screens as a new layout"><Plus /></button>
          </form>
          <div className="layout-list-items">
            {layouts.length === 0 && <p className="layout-list-empty">{error ?? (loading ? "Loading layouts..." : "No layouts saved yet.")}</p>}
            {layouts.map((l) => (
              <button key={l.id} className="layout-list-item" aria-current={l.id === activeId ? "true" : undefined} onClick={() => choose(l.id)}>
                <span className="layout-thumb"><MiniLayoutPreview monitors={l.monitors} scale={thumbScale} labels={false} /></span>
                <span className="layout-list-text">
                  <strong>{l.emoji ? `${l.emoji} ` : ""}{l.name}</strong>
                  <small>{l.monitors.length} display{l.monitors.length === 1 ? "" : "s"}{l.aliases?.length ? ` · ${l.aliases.join(", ")}` : ""}</small>
                </span>
                <span className="layout-list-badges">
                  {l.id === currentLayout && <span className="layout-badge layout-badge-current">Current</span>}
                  {l.id === pendingLayout && <span className="layout-badge">On wake</span>}
                </span>
              </button>
            ))}
          </div>
        </aside>
      )}
      {active ? (
        <LayoutEditor
          key={active.id}
          layout={active}
          isCurrent={active.id === currentLayout}
          showBack={!wide}
          onBack={() => choose(null)}
          onDirtyChange={setDirty}
          onDeleted={() => { setDirty(false); setSelectedId(null); }}
        />
      ) : wide ? (
        <section className="layout-editor layout-editor-empty"><p>Select a layout to edit it.</p></section>
      ) : null}
    </div>
  );
}

function LayoutEditor({ layout, isCurrent, showBack, onBack, onDirtyChange, onDeleted }: {
  layout: Layout; isCurrent: boolean; showBack: boolean; onBack: () => void; onDirtyChange: (dirty: boolean) => void; onDeleted: () => void;
}) {
  const storeMonitors = useStore((s) => s.monitors);
  const audioSinks = useStore((s) => s.audioSinks);
  const saveLayoutEdits = useStore((s) => s.saveLayoutEdits);
  const updateLayout = useStore((s) => s.updateLayout);
  const switchLayout = useStore((s) => s.switchLayout);
  const removeLayout = useStore((s) => s.removeLayout);
  const switching = useStore((s) => s.switching);

  const [base, setBase] = useState(() => draftOf(layout));
  const [draft, setDraft] = useState(base);
  const dirty = !sameDraft(base, draft);
  // Adopt a newer server copy (a save, a recapture, another client) only when
  // there are no local edits to lose.
  const incoming = draftOf(layout);
  if (!sameDraft(incoming, base)) {
    setBase(incoming);
    if (!dirty) setDraft(incoming);
  }
  useEffect(() => { onDirtyChange(dirty); }, [dirty, onDirtyChange]);
  useEffect(() => () => onDirtyChange(false), [onDirtyChange]);

  const [selectedKey, setSelectedKey] = useState(() => (layout.monitors[0] ? monitorKey(layout.monitors[0]) : ""));
  const [busy, setBusy] = useState<null | "save" | "apply" | "capture">(null);
  const [status, setStatus] = useState<Status>(null);
  const [aliasInput, setAliasInput] = useState("");

  // Every display this layout could use: its own, plus every display the
  // desktop knows (connected or remembered), in a stable order.
  const candidates = useMemo(() => {
    const byKey = new Map<string, { key: string; name: string; info?: Monitor }>();
    for (const m of base.monitors) byKey.set(monitorKey(m), { key: monitorKey(m), name: m.name });
    for (const m of storeMonitors) {
      if (!m.edid && !m.port) continue;
      const key = monitorKey(m);
      const existing = byKey.get(key);
      byKey.set(key, { key, name: existing?.name ?? (m.friendly_name || m.name), info: m });
    }
    return [...byKey.values()];
  }, [base.monitors, storeMonitors]);

  const included = new Map(draft.monitors.map((m) => [monitorKey(m), m]));
  const selected = included.get(selectedKey);
  const selectedCandidate = candidates.find((c) => c.key === selectedKey) ?? candidates[0];
  const problem = arrangementProblem(draft.monitors);

  const setMonitors = (fn: (monitors: LayoutMonitor[]) => LayoutMonitor[]) => {
    setStatus(null);
    setDraft((d) => ({ ...d, monitors: fn(d.monitors) }));
  };
  const patchSelected = (patch: Partial<LayoutMonitor>) => setMonitors((monitors) => {
    const index = monitors.findIndex((m) => monitorKey(m) === selectedKey);
    if (index < 0) return monitors;
    const before = rectOf(monitors[index]);
    const next = monitors.map((m, i) => (i === index ? { ...m, ...patch } : m));
    const after = rectOf(next[index]);
    // Resizing keeps neighbours flush: displays beyond the changed edge move
    // with it instead of ending up overlapped or detached.
    const dw = after.w - before.w, dh = after.h - before.h;
    return next.map((m, i) => {
      if (i === index) return m;
      const r = rectOf(m);
      return {
        ...m,
        position_x: dw && r.x >= before.x + before.w - 0.5 ? Math.round(m.position_x + dw) : m.position_x,
        position_y: dh && r.y >= before.y + before.h - 0.5 ? Math.round(m.position_y + dh) : m.position_y,
      };
    });
  });
  const setIncluded = (key: string, on: boolean) => setMonitors((monitors) => {
    if (!on) {
      const rest = monitors.filter((m) => monitorKey(m) !== key);
      if (rest.length && !rest.some((m) => m.primary)) rest[0] = { ...rest[0], primary: true };
      return rest;
    }
    const candidate = candidates.find((c) => c.key === key);
    const original = base.monitors.find((m) => monitorKey(m) === key);
    let added: LayoutMonitor;
    if (original) added = { ...original, primary: monitors.length === 0 };
    else if (candidate?.info) added = newLayoutMonitor(candidate.info, monitors);
    else return monitors;
    const others = monitors.map(rectOf);
    const pos = settleOnDrop(rectOf(added), others);
    return [...monitors, { ...added, position_x: pos.x, position_y: pos.y }];
  });
  const makePrimary = (key: string) => setMonitors((monitors) => monitors.map((m) => ({ ...m, primary: monitorKey(m) === key })));

  const save = async (): Promise<boolean> => {
    if (problem) { setStatus({ kind: "warn", text: problem }); return false; }
    const err = await saveLayoutEdits(layout.id, { ...draft, name: draft.name.trim(), monitors: normalized(draft.monitors) });
    if (err) { setStatus({ kind: "warn", text: err }); return false; }
    setBase(draft); // the server copy arrives with the next poll
    setStatus({ kind: "ok", text: "Saved." });
    return true;
  };
  const run = async (kind: "save" | "apply" | "capture") => {
    if (busy) return;
    setBusy(kind);
    try {
      if (kind === "save") await save();
      else if (kind === "apply") {
        if (dirty && !(await save())) return;
        await switchLayout(layout.id);
        const notice = useStore.getState().layoutNotice;
        setStatus(notice ? { kind: notice.kind === "warn" ? "warn" : "ok", text: notice.text } : { kind: "ok", text: "Applied." });
      } else {
        if (dirty && !confirm("Replace your unsaved edits with the displays as they are now?")) return;
        if (await updateLayout(layout.id, { captureMonitors: true })) {
          setDraft(base); // drop edits; the recaptured copy replaces both on the next poll
          setStatus({ kind: "ok", text: "Captured the current displays." });
        }
      }
    } finally { setBusy(null); }
  };
  const addAlias = () => {
    const alias = aliasInput.trim().replace(/,$/, "");
    if (alias && !draft.aliases.includes(alias)) setDraft((d) => ({ ...d, aliases: [...d.aliases, alias] }));
    setAliasInput("");
  };

  const info = selectedCandidate?.info;
  const modes = info?.modes ?? [];
  const current = selected ?? (selectedCandidate ? base.monitors.find((m) => monitorKey(m) === selectedCandidate.key) : undefined);
  const resolutions = resolutionsOf(modes);
  if (current && !resolutions.some((r) => r.width === current.width && r.height === current.height)) resolutions.unshift({ width: current.width, height: current.height });
  const rates = current ? ratesFor(modes, current.width, current.height) : [];
  if (current && current.refresh_rate && !rates.some((r) => Math.abs(r - current.refresh_rate) < 0.01)) rates.unshift(current.refresh_rate);
  const scales = current ? scalesFor(modes, current.width, current.height, current.refresh_rate) : [1];
  if (current && !scales.some((s) => Math.abs(s - (current.scale || 1)) < 0.01)) scales.push(current.scale || 1);
  const fieldsDisabled = !selected;

  return (
    <section className="layout-editor" aria-label={`Edit ${layout.name}`}>
      <header className="layout-editor-head">
        {showBack && <button className="layout-icon-button" aria-label="Back to layouts" onClick={onBack}><ArrowLeft /></button>}
        <input className="layout-emoji" aria-label="Emoji" value={draft.emoji} placeholder="+" onChange={(e) => setDraft((d) => ({ ...d, emoji: e.target.value }))} />
        <input className="layout-name" aria-label="Layout name" value={draft.name} onChange={(e) => setDraft((d) => ({ ...d, name: e.target.value }))} />
        <span className={`layout-badge layout-badge-current ${isCurrent ? "" : "layout-badge-hidden"}`} aria-hidden={!isCurrent}>Current</span>
      </header>

      <div className="layout-aliases" aria-label="Aliases">
        <span className="layout-field-label">Aliases</span>
        {draft.aliases.map((a) => (
          <span key={a} className="layout-chip">{a}<button aria-label={`Remove alias ${a}`} onClick={() => setDraft((d) => ({ ...d, aliases: d.aliases.filter((x) => x !== a) }))}><X /></button></span>
        ))}
        <input aria-label="Add alias" placeholder="Add alias" value={aliasInput} onChange={(e) => { if (e.target.value.endsWith(",")) { setAliasInput(e.target.value); setTimeout(addAlias); } else setAliasInput(e.target.value); }}
          onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); addAlias(); } }} onBlur={addAlias} />
      </div>

      <ArrangementCanvas
        monitors={draft.monitors}
        selectedKey={selectedKey}
        onSelect={setSelectedKey}
        onMove={(key, x, y) => setMonitors((ms) => ms.map((m) => (monitorKey(m) === key ? { ...m, position_x: x, position_y: y } : m)))}
      />

      <div className="layout-displays" role="tablist" aria-label="Displays">
        {candidates.map((c) => {
          const on = included.has(c.key);
          return (
            <button key={c.key} role="tab" aria-selected={c.key === selectedKey} className="layout-display-tab" data-included={on} onClick={() => setSelectedKey(c.key)}>
              <MonitorIcon />
              <span>{c.name}</span>
              {included.get(c.key)?.primary && <Star className="layout-primary-star" aria-label="primary" />}
            </button>
          );
        })}
      </div>

      <div className="layout-inspector">
        <label className="layout-switch-row">
          <span>Enabled</span>
          <input type="checkbox" role="switch" checked={!!selected} disabled={!selectedCandidate || (!selected && !selectedCandidate.info && !base.monitors.some((m) => monitorKey(m) === selectedCandidate.key))}
            onChange={(e) => selectedCandidate && setIncluded(selectedCandidate.key, e.target.checked)} />
        </label>
        <label className="layout-switch-row">
          <span>Primary</span>
          <input type="checkbox" role="switch" checked={!!selected?.primary} disabled={fieldsDisabled || !!selected?.primary} onChange={() => makePrimary(selectedKey)} />
        </label>
        <label className="layout-field">
          <span className="layout-field-label">Resolution</span>
          <select disabled={fieldsDisabled} value={current ? `${current.width}x${current.height}` : ""} onChange={(e) => {
            const [width, height] = e.target.value.split("x").map(Number);
            const r = ratesFor(modes, width, height);
            const rate = r.find((x) => Math.abs(x - (current?.refresh_rate ?? 60)) < 0.5) ?? r[0] ?? current?.refresh_rate ?? 60;
            const allowed = scalesFor(modes, width, height, rate);
            const scale = allowed.some((s) => Math.abs(s - (current?.scale || 1)) < 0.01) ? current?.scale || 1 : allowed[0];
            patchSelected({ width, height, refresh_rate: rate, scale });
          }}>
            {resolutions.map((r) => <option key={`${r.width}x${r.height}`} value={`${r.width}x${r.height}`}>{r.width} x {r.height}</option>)}
          </select>
        </label>
        <label className="layout-field">
          <span className="layout-field-label">Refresh rate</span>
          <select disabled={fieldsDisabled} value={current ? String(rates.find((r) => Math.abs(r - current.refresh_rate) < 0.01) ?? current.refresh_rate) : ""} onChange={(e) => patchSelected({ refresh_rate: Number(e.target.value) })}>
            {rates.map((r) => <option key={r} value={String(r)}>{formatRate(r)}</option>)}
          </select>
        </label>
        <label className="layout-field layout-field-wide">
          <span className="layout-field-label">Scale</span>
          <select disabled={fieldsDisabled} value={current ? String(scales.find((s) => Math.abs(s - (current.scale || 1)) < 0.01) ?? 1) : ""} onChange={(e) => patchSelected({ scale: Number(e.target.value) })}>
            {scales.map((s) => <option key={s} value={String(s)}>{formatScalePercent(s) ?? "100%"}</option>)}
          </select>
        </label>
        <div className="layout-field layout-field-wide layout-position">
          <span className="layout-field-label">Position</span>
          <NumberField label="X" disabled={fieldsDisabled} value={current?.position_x ?? 0} onCommit={(x) => patchSelected({ position_x: x })} />
          <NumberField label="Y" disabled={fieldsDisabled} value={current?.position_y ?? 0} onCommit={(y) => patchSelected({ position_y: y })} />
        </div>
      </div>

      <label className="layout-field layout-audio">
        <span className="layout-field-label">Audio output</span>
        <select value={draft.audio.name} onChange={(e) => {
          const sink = audioSinks.find((s) => s.name === e.target.value);
          const audio = sink ? { name: sink.name, description: sink.description || sink.name } : base.audio.name === e.target.value ? base.audio : NO_AUDIO;
          setStatus(null);
          setDraft((d) => ({ ...d, audio }));
        }}>
          <option value="">Don't change</option>
          {audioSinks.map((s) => <option key={s.name} value={s.name}>{s.description || s.name}</option>)}
          {[base.audio, draft.audio].filter((a, i, all) => a.name && !audioSinks.some((s) => s.name === a.name) && all.findIndex((x) => x.name === a.name) === i)
            .map((a) => <option key={a.name} value={a.name}>{a.description || a.name} (not connected)</option>)}
        </select>
      </label>

      <p className={`layout-status layout-status-${status?.kind ?? (problem ? "warn" : "info")}`} role="status" aria-live="polite">
        {status?.text ?? problem ?? (dirty ? "Unsaved changes." : " ")}
      </p>

      <footer className="layout-actions">
        <button className="layout-action layout-action-danger layout-action-compact" aria-label="Delete layout" onClick={() => void removeLayout(layout.id).then(() => { if (!useStore.getState().layouts.some((l) => l.id === layout.id)) onDeleted(); })}><Trash2 /><span>Delete</span></button>
        <button className="layout-action layout-action-compact" aria-label="Use current displays" disabled={!!busy} onClick={() => void run("capture")} title="Replace this layout's displays with how they are set up right now"><ScanLine /><span>Use current</span></button>
        <span className="layout-actions-spacer" />
        <button className="layout-action layout-action-compact" aria-label="Revert changes" disabled={!dirty || !!busy} onClick={() => { setDraft(base); setStatus(null); }}><RotateCcw /><span>Revert</span></button>
        <button className="layout-action" disabled={!dirty || !!problem || !draft.name.trim() || !!busy} onClick={() => void run("save")}><Check /><span>{busy === "save" ? "Saving..." : "Save"}</span></button>
        <button className="layout-action layout-action-primary" disabled={!!problem || !draft.name.trim() || !!busy || switching} onClick={() => void run("apply")}><span>{busy === "apply" ? "Applying..." : dirty ? "Save & apply" : "Apply"}</span></button>
      </footer>
    </section>
  );
}

/** A number input that commits on blur/Enter, so typing "-1" doesn't move the
 *  display through intermediate values. */
function NumberField({ label, value, disabled, onCommit }: { label: string; value: number; disabled: boolean; onCommit: (value: number) => void }) {
  const [text, setText] = useState(String(value));
  const [last, setLast] = useState(value);
  if (value !== last) { setLast(value); setText(String(value)); }
  const commit = () => {
    const n = Math.round(Number(text));
    if (Number.isFinite(n) && n !== value) onCommit(n);
    else setText(String(value));
  };
  return (
    <label className="layout-number">
      <span>{label}</span>
      <input inputMode="numeric" disabled={disabled} value={text} onChange={(e) => setText(e.target.value)} onBlur={commit} onKeyDown={(e) => { if (e.key === "Enter") commit(); }} />
    </label>
  );
}

/** Drag displays to arrange them. The view's frame is padded and frozen while
 *  a drag is in progress, so the picture never rescales under the finger. */
function ArrangementCanvas({ monitors, selectedKey, onSelect, onMove }: {
  monitors: LayoutMonitor[]; selectedKey: string; onSelect: (key: string) => void; onMove: (key: string, x: number, y: number) => void;
}) {
  const box = useRef<HTMLDivElement>(null);
  const [size, setSize] = useState({ w: 0, h: 0 });
  const [sticky, setSticky] = useState<Rect | null>(null);
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => { setSize({ w: el.clientWidth, h: el.clientHeight }); setSticky(null); };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const drag = useRef<{ key: string; pointer: number; startX: number; startY: number; origin: Rect; frame: Rect; scale: number } | null>(null);
  const [frozen, setFrozen] = useState<{ frame: Rect; scale: number; key: string } | null>(null);

  const rects = monitors.map(rectOf);
  const b = boundsOf(rects);
  // The frame is sticky: it re-fits only when a display would leave it or the
  // arrangement shrinks to a fraction of it, so moving one display doesn't
  // shift every other one on screen.
  const fits = (f: Rect) => b.x >= f.x && b.y >= f.y && b.x + b.w <= f.x + f.w && b.y + b.h <= f.y + f.h && b.w * b.h >= f.w * f.h * 0.03;
  let liveFrame = sticky;
  if (!liveFrame || !fits(liveFrame)) {
    const pad = Math.max(b.w, b.h) * 0.12;
    liveFrame = { x: b.x - pad, y: b.y - pad, w: b.w + pad * 2, h: b.h + pad * 2 };
    // Match the canvas aspect so the padding is usable in both directions.
    if (size.w && size.h) {
      const want = size.w / size.h;
      if (liveFrame.w / liveFrame.h < want) { const w = liveFrame.h * want; liveFrame = { ...liveFrame, x: liveFrame.x - (w - liveFrame.w) / 2, w }; }
      else { const h = liveFrame.w / want; liveFrame = { ...liveFrame, y: liveFrame.y - (h - liveFrame.h) / 2, h }; }
    }
    const same = sticky && Math.abs(sticky.x - liveFrame.x) < 0.5 && Math.abs(sticky.y - liveFrame.y) < 0.5 && Math.abs(sticky.w - liveFrame.w) < 0.5 && Math.abs(sticky.h - liveFrame.h) < 0.5;
    if (!frozen && !same) setSticky(liveFrame);
  }
  const liveScale = size.w && size.h ? Math.min(size.w / liveFrame.w, size.h / liveFrame.h) : 0;
  const frame = frozen?.frame ?? liveFrame;
  const scale = frozen?.scale ?? liveScale;
  const offX = (size.w - frame.w * scale) / 2;
  const offY = (size.h - frame.h * scale) / 2;

  const keyMove = (e: ReactKeyboardEvent, m: LayoutMonitor) => {
    const step = e.shiftKey ? 100 : 10;
    const d = { ArrowLeft: [-step, 0], ArrowRight: [step, 0], ArrowUp: [0, -step], ArrowDown: [0, step] }[e.key];
    if (!d) return;
    e.preventDefault();
    onMove(monitorKey(m), m.position_x + d[0], m.position_y + d[1]);
  };

  return (
    <div ref={box} className="layout-canvas" aria-label="Arrangement. Drag a display to move it; it snaps to the edges of the others.">
      {scale > 0 && monitors.map((m, i) => {
        const key = monitorKey(m);
        const r = rects[i];
        const w = r.w * scale, h = r.h * scale;
        return (
          <div
            key={key}
            role="button"
            tabIndex={0}
            aria-label={`${m.name}, ${m.width} by ${m.height}${m.primary ? ", primary" : ""}. Arrow keys move it.`}
            aria-pressed={key === selectedKey}
            className="layout-canvas-monitor"
            data-selected={key === selectedKey}
            data-primary={m.primary}
            data-dragging={frozen?.key === key}
            style={{ transform: `translate(${offX + (r.x - frame.x) * scale}px, ${offY + (r.y - frame.y) * scale}px)`, width: w, height: h }}
            onKeyDown={(e) => keyMove(e, m)}
            onPointerDown={(e) => {
              e.preventDefault();
              onSelect(key);
              e.currentTarget.setPointerCapture(e.pointerId);
              drag.current = { key, pointer: e.pointerId, startX: e.clientX, startY: e.clientY, origin: r, frame, scale };
              setFrozen({ frame, scale, key });
            }}
            onPointerMove={(e) => {
              const d = drag.current;
              if (!d || d.pointer !== e.pointerId) return;
              const moving = { ...d.origin, x: d.origin.x + (e.clientX - d.startX) / d.scale, y: d.origin.y + (e.clientY - d.startY) / d.scale };
              const others = rects.filter((_, j) => j !== i);
              const p = snapWhileDragging(moving, others, 16 / d.scale);
              if (p.x !== m.position_x || p.y !== m.position_y) onMove(key, p.x, p.y);
            }}
            onPointerUp={(e) => {
              const d = drag.current;
              if (!d || d.pointer !== e.pointerId) return;
              drag.current = null;
              const p = settleOnDrop(r, rects.filter((_, j) => j !== i));
              if (p.x !== m.position_x || p.y !== m.position_y) onMove(key, p.x, p.y);
              setFrozen(null);
            }}
            onPointerCancel={() => { drag.current = null; setFrozen(null); }}
          >
            <span className="layout-canvas-name">{m.name}</span>
            {w >= 84 && h >= 40 && <span className="layout-canvas-meta">{m.width}x{m.height}{formatScalePercent(m.scale) ? ` @${formatScalePercent(m.scale)}` : ""}</span>}
          </div>
        );
      })}
    </div>
  );
}
