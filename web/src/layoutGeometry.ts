import type { LayoutMonitor, Monitor, MonitorMode } from "./api";
import { logicalMonitorRect } from "./utils";

export type Rect = { x: number; y: number; w: number; h: number };

/** Stable identity of a layout monitor: EDID, else its port. */
export function monitorKey(m: { edid?: string; port?: string }): string {
  return m.edid || `port:${m.port ?? ""}`;
}

export function rectOf(m: LayoutMonitor): Rect {
  return logicalMonitorRect(m);
}

export function boundsOf(rects: Rect[]): Rect {
  if (rects.length === 0) return { x: 0, y: 0, w: 1920, h: 1080 };
  let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
  for (const r of rects) {
    minX = Math.min(minX, r.x);
    minY = Math.min(minY, r.y);
    maxX = Math.max(maxX, r.x + r.w);
    maxY = Math.max(maxY, r.y + r.h);
  }
  return { x: minX, y: minY, w: maxX - minX, h: maxY - minY };
}

function overlap1D(a0: number, a1: number, b0: number, b1: number) {
  return Math.min(a1, b1) - Math.max(a0, b0);
}

/** Two rectangles share an edge segment (display servers need every monitor
 *  connected to the others this way: no gaps, no overlaps). */
export function touches(a: Rect, b: Rect): boolean {
  const eps = 0.5;
  const sideBySide = (Math.abs(a.x + a.w - b.x) < eps || Math.abs(b.x + b.w - a.x) < eps) && overlap1D(a.y, a.y + a.h, b.y, b.y + b.h) > eps;
  const stacked = (Math.abs(a.y + a.h - b.y) < eps || Math.abs(b.y + b.h - a.y) < eps) && overlap1D(a.x, a.x + a.w, b.x, b.x + b.w) > eps;
  return sideBySide || stacked;
}

export function overlaps(a: Rect, b: Rect): boolean {
  return overlap1D(a.x, a.x + a.w, b.x, b.x + b.w) > 0.5 && overlap1D(a.y, a.y + a.h, b.y, b.y + b.h) > 0.5;
}

/** Problems that would make the display server reject the arrangement. */
export function arrangementProblem(monitors: LayoutMonitor[]): string | null {
  if (monitors.length === 0) return "Include at least one display.";
  const rects = monitors.map(rectOf);
  for (let i = 0; i < rects.length; i++) {
    for (let j = i + 1; j < rects.length; j++) {
      if (overlaps(rects[i], rects[j])) return `${monitors[i].name} and ${monitors[j].name} overlap.`;
    }
  }
  if (rects.length > 1) {
    // Every display must be reachable from the first through shared edges.
    const seen = new Set([0]);
    const queue = [0];
    while (queue.length) {
      const i = queue.shift()!;
      rects.forEach((r, j) => {
        if (!seen.has(j) && touches(rects[i], r)) { seen.add(j); queue.push(j); }
      });
    }
    const loose = monitors.find((_, i) => !seen.has(i));
    if (loose) return `${loose.name} must touch another display along an edge.`;
  }
  if (monitors.filter((m) => m.primary).length !== 1) return "Choose a primary display.";
  return null;
}

/** Candidate positions that put `moving` flush against an edge of `other`. */
function attachPoints(moving: Rect, other: Rect): { x: number; y: number }[] {
  const xs = [other.x - moving.w, other.x + other.w];
  const ys = [other.y - moving.h, other.y + other.h];
  const alignX = [other.x, other.x + other.w - moving.w, other.x + (other.w - moving.w) / 2];
  const alignY = [other.y, other.y + other.h - moving.h, other.y + (other.h - moving.h) / 2];
  const points: { x: number; y: number }[] = [];
  for (const x of xs) {
    points.push({ x, y: moving.y });
    for (const y of alignY) points.push({ x, y });
  }
  for (const y of ys) {
    points.push({ x: moving.x, y });
    for (const x of alignX) points.push({ x, y });
  }
  return points;
}

/** While dragging: snap each axis to a nearby edge or alignment of another
 *  display, within `threshold` logical pixels. */
export function snapWhileDragging(moving: Rect, others: Rect[], threshold: number): { x: number; y: number } {
  let x = moving.x, y = moving.y;
  let bestX = threshold, bestY = threshold;
  for (const o of others) {
    for (const cx of [o.x - moving.w, o.x + o.w, o.x, o.x + o.w - moving.w]) {
      const d = Math.abs(cx - moving.x);
      if (d < bestX) { bestX = d; x = cx; }
    }
    for (const cy of [o.y - moving.h, o.y + o.h, o.y, o.y + o.h - moving.h]) {
      const d = Math.abs(cy - moving.y);
      if (d < bestY) { bestY = d; y = cy; }
    }
  }
  return { x: Math.round(x), y: Math.round(y) };
}

/** On release: if the display ended up detached or overlapping, move it to
 *  the nearest position where it sits flush against another display. */
export function settleOnDrop(moving: Rect, others: Rect[]): { x: number; y: number } {
  if (others.length === 0) return { x: Math.round(moving.x), y: Math.round(moving.y) };
  const valid = (r: Rect) => others.some((o) => touches(r, o)) && !others.some((o) => overlaps(r, o));
  if (valid(moving)) return { x: Math.round(moving.x), y: Math.round(moving.y) };
  let best: { x: number; y: number } | null = null;
  let bestD = Infinity;
  for (const o of others) {
    for (const p of attachPoints(moving, o)) {
      const r = { ...moving, ...p };
      if (!valid(r)) continue;
      const d = Math.hypot(p.x - moving.x, p.y - moving.y);
      if (d < bestD) { bestD = d; best = p; }
    }
  }
  const p = best ?? { x: moving.x, y: moving.y };
  return { x: Math.round(p.x), y: Math.round(p.y) };
}

/** Distinct resolutions a display offers, largest first. */
export function resolutionsOf(modes: MonitorMode[]): { width: number; height: number }[] {
  const seen = new Map<string, { width: number; height: number }>();
  for (const m of modes) seen.set(`${m.width}x${m.height}`, { width: m.width, height: m.height });
  return [...seen.values()].sort((a, b) => b.width * b.height - a.width * a.height || b.width - a.width);
}

export function ratesFor(modes: MonitorMode[], width: number, height: number): number[] {
  const rates = modes.filter((m) => m.width === width && m.height === height).map((m) => m.refresh_rate);
  return [...new Set(rates.map((r) => Math.round(r * 1000) / 1000))].sort((a, b) => b - a);
}

export function scalesFor(modes: MonitorMode[], width: number, height: number, rate: number): number[] {
  const mode = modes.find((m) => m.width === width && m.height === height && Math.abs(m.refresh_rate - rate) < 0.01)
    ?? modes.find((m) => m.width === width && m.height === height);
  const scales = mode?.scales ?? [];
  const rounded = [...new Set(scales.map((s) => Math.round(s * 100) / 100))].sort((a, b) => a - b);
  return rounded.length ? rounded : [1];
}

/** A new layout entry for a display being added to the arrangement: its
 *  current or preferred mode, placed to the right of everything else. */
export function newLayoutMonitor(monitor: Monitor, existing: LayoutMonitor[]): LayoutMonitor {
  const modes = monitor.modes ?? [];
  const mode = monitor.active
    ? { width: monitor.active.width, height: monitor.active.height, refresh_rate: monitor.active.refresh_rate }
    : modes.find((m) => m.preferred) ?? modes[0] ?? { width: 1920, height: 1080, refresh_rate: 60 };
  const scale = monitor.active?.scale || 1;
  const bounds = boundsOf(existing.map(rectOf));
  return {
    name: monitor.friendly_name || monitor.name,
    edid: monitor.edid,
    port: monitor.port,
    width: mode.width,
    height: mode.height,
    refresh_rate: mode.refresh_rate,
    scale,
    primary: existing.length === 0,
    position_x: existing.length ? Math.round(bounds.x + bounds.w) : 0,
    position_y: existing.length ? Math.round(bounds.y) : 0,
  };
}

/** Shift an arrangement so it starts at 0,0 (as the server stores it). */
export function normalized(monitors: LayoutMonitor[]): LayoutMonitor[] {
  if (monitors.length === 0) return monitors;
  const minX = Math.min(...monitors.map((m) => m.position_x));
  const minY = Math.min(...monitors.map((m) => m.position_y));
  return monitors.map((m) => ({ ...m, position_x: m.position_x - minX, position_y: m.position_y - minY }));
}
