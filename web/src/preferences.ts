import { STARTER_RECENTS } from "./keyboardData";
import { parseSettings } from "./trackpadSettings";
import type { Layout, Monitor } from "./api";

function readPreference(key: string): unknown {
  try {
    const saved = localStorage.getItem(key);
    return saved === null ? undefined : JSON.parse(saved) as unknown;
  } catch {
    return undefined;
  }
}

export function savePreference(key: string, value: unknown): void {
  try {
    localStorage.setItem(key, JSON.stringify(value));
  } catch {
    // Storage may be disabled or full. Settings still work for this session.
  }
}

export function loadSettings() {
  return parseSettings(readPreference("ottoman-trackpad-settings"));
}

export function loadRecentEmoji(): string[] {
  const saved = readPreference("ottoman-recent-emoji");
  if (!Array.isArray(saved)) return [...STARTER_RECENTS];
  // Validate a bounded emoji-only sequence without eagerly importing the full
  // Unicode catalogue. Allow joiners, flags, keycaps, selectors, and skin tones.
  const emojiSequence = /^(?:\p{Extended_Pictographic}|\p{Regional_Indicator}|[0-9#*]\uFE0F?\u20E3)(?:\p{Extended_Pictographic}|\p{Regional_Indicator}|\p{Emoji_Modifier}|(?:\u200D|\uFE0F)|[\u{E0020}-\u{E007F}])*$/u;
  return [...new Set(saved.filter((value): value is string =>
    typeof value === "string" && value.length <= 64 && emojiSequence.test(value),
  ))].slice(0, 12);
}

/** What the desktop last looked like, so the remote opens with its screens and
 *  layouts already listed instead of filling in as requests answer. */
export interface DesktopSnapshot { monitors: Monitor[]; layouts: Layout[]; currentLayout: string }
const SNAPSHOT_KEY = "ottoman-desktop-snapshot";

/** Drop what may have changed since: power, volume, brightness and activity
 *  are unknown until the device is asked again. */
export function withoutLiveState(monitor: Monitor): Monitor {
  const known = { ...monitor };
  delete known.tv_state;
  delete known.brightness;
  delete known.active;
  return known;
}

export function saveDesktopSnapshot({ monitors, layouts, currentLayout }: DesktopSnapshot): void {
  // An unpaired TV can't be controlled, and without its state nothing says so.
  const usable = monitors.filter(monitor => monitor.tv_state?.paired !== false);
  savePreference(SNAPSHOT_KEY, { monitors: usable.map(withoutLiveState), layouts, currentLayout });
}

export function clearDesktopSnapshot(): void {
  try { localStorage.removeItem(SNAPSHOT_KEY); } catch { /* nothing stored */ }
}

export function loadDesktopSnapshot(): DesktopSnapshot {
  const saved = readPreference(SNAPSHOT_KEY) as Partial<DesktopSnapshot> | null | undefined;
  const monitors = Array.isArray(saved?.monitors) ? saved.monitors.filter(item => typeof item?.edid === "string") : [];
  const layouts = Array.isArray(saved?.layouts) ? saved.layouts.filter(item => typeof item?.id === "string" && Array.isArray(item.monitors)) : [];
  return { monitors: monitors.map(withoutLiveState), layouts, currentLayout: typeof saved?.currentLayout === "string" ? saved.currentLayout : "" };
}
