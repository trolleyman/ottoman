import { create } from "zustand";
import { describeApiError } from "./errors";
import { OttomanClient, type StatusResponse, type Layout, type LayoutAudio, type LayoutMonitor, type Monitor, type AudioSink, type MonitorSettingsRequest } from "./api";
import { sortedLayouts, sortedMonitors } from "./utils";
import { clearDesktopSnapshot, loadDesktopSnapshot, saveDesktopSnapshot } from "./preferences";

export const client = new OttomanClient({
  WITH_CREDENTIALS: true,
});

type AgentOnlineStatus = "online" | "offline" | "waking" | "shutting_down";

/** Turn the verified switch outcome into a user-facing notice. Only "applied"
 *  is silently fine; the others mean the screen may not match what was asked
 *  for, which the user needs to know rather than being told it worked.
 *
 *  wasCurrent says the user re-selected the layout they were already on. That
 *  makes "nothing changed" the expected answer rather than a warning sign. */
function noticeForOutcome(
  outcome: string | undefined,
  message: string | undefined,
  wasCurrent: boolean,
): { kind: "ok" | "warn"; text: string } | null {
  switch (outcome) {
    case "applied":
      return null;
    case "already-active":
      return wasCurrent
        ? { kind: "ok", text: "Already on this layout — nothing to change." }
        : {
          kind: "warn",
          text: "Nothing changed — the display server already reported this layout as active. If the screen disagrees, its state has drifted.",
        };
    case "rolled-back":
      return {
        kind: "warn",
        text: "The layout was applied but the display server reverted it moments later. The displays may not support this configuration right now.",
      };
    case "mismatch":
      return {
        kind: "warn",
        text: "The switch was accepted but the display never matched the layout.",
      };
    case "unverified":
      return { kind: "ok", text: "Switched (result could not be verified)." };
    default:
      return message ? { kind: "ok", text: message } : null;
  }
}

interface OttomanStore {
  // ── Auth ──────────────────────────────────────────────
  authed: boolean | null;
  checkAuth: () => Promise<void>;
  login: (token: string) => Promise<{ success: boolean; message?: string }>;
  logout: () => Promise<void>;

  // ── Agent Status ──────────────────────────────────────
  agentStatus: AgentOnlineStatus;
  agentInfo: StatusResponse | null;
  agentLoading: boolean;

  // ── Layouts ───────────────────────────────────────────
  layouts: Layout[];
  currentLayout: string;
  /**
   * A layout picked while the desktop was unreachable. The controller holds it
   * and applies it when the machine next answers, so choosing "TV" from the
   * phone decides where it comes up.
   */
  pendingLayout: string;
  layoutsLoading: boolean;
  layoutsError: string | null;
  switching: boolean;
  /** Result of the last layout switch, shown inline. The display server can
   *  accept a switch and then revert it, or report nothing changed, so the UI
   *  reports what actually happened rather than assuming success. */
  layoutNotice: { kind: "ok" | "warn"; text: string } | null;

  // ── Monitors ──────────────────────────────────────────
  monitors: Monitor[];
  monitorsLoading: boolean;
  monitorsError: string | null;

  // ── Audio ─────────────────────────────────────────────
  audioSinks: AudioSink[];
  audioLoading: boolean;
  audioError: string | null;

  // ── Refresh key (for WebSocket reconnect) ─────────────
  refreshKey: number;

  // ── Actions ───────────────────────────────────────────
  refreshAll: (silent: boolean) => Promise<void>;
  fetchAgentStatus: (silent: boolean) => Promise<void>;
  fetchLayouts: (silent: boolean) => Promise<void>;
  fetchMonitors: (silent: boolean) => Promise<void>;
  fetchAudioSinks: (silent: boolean) => Promise<void>;

  // ── Audio Actions ─────────────────────────────────────
  setSinkVolume: (name: string, volume: number) => Promise<void>;
  setSinkMute: (name: string, muted: boolean) => Promise<void>;
  setSinkDefault: (name: string) => Promise<void>;

  // ── Monitor Control Actions ───────────────────────────
  setMonitorBrightness: (edid: string, brightness: number) => Promise<void>;
  setMonitorPower: (edid: string, on: boolean) => Promise<void>;
  probeMonitorPower: (edid: string) => Promise<boolean>;
  saveMonitorSettings: (settings: MonitorSettingsRequest) => Promise<boolean>;
  setMonitorVolume: (edid: string, volume: number) => Promise<void>;
  setMonitorMute: (edid: string, muted: boolean) => Promise<void>;
  pairMonitor: (edid: string) => Promise<void>;

  // ── Layout Actions ────────────────────────────────────
  switchLayout: (id: string) => Promise<void>;
  dismissLayoutNotice: () => void;
  removeLayout: (id: string) => Promise<void>;
  saveCurrentLayout: (name: string, emoji: string) => Promise<void>;
  updateLayout: (
    id: string,
    changes: {
      name?: string;
      emoji?: string;
      aliases?: string[];
      /** Replace the layout's monitors with the current display setup. */
      captureMonitors?: boolean;
    },
  ) => Promise<boolean>;
  /** Save an edited layout (meta and monitors) without alerts: resolves to an
   *  error message for the editor to show inline, or null on success. */
  saveLayoutEdits: (
    id: string,
    edits: { name: string; emoji: string; aliases: string[]; monitors: LayoutMonitor[]; audio: LayoutAudio },
  ) => Promise<string | null>;

  // ── Power Actions ─────────────────────────────────────
  wake: (target?: "linux" | "windows") => Promise<void>;
  shutdown: () => Promise<void>;
  reboot: (target: "linux" | "windows") => Promise<void>;

  // ── Polling Control ───────────────────────────────────
  startPolling: () => void;
  stopPolling: () => void;

  // ── Internal ──────────────────────────────────────────
  _pollTimer: ReturnType<typeof setInterval> | null;
  _inflightAgentStatus: Promise<void> | null;
  _inflightLayouts: Promise<void> | null;
  _inflightMonitors: Promise<void> | null;
  _inflightAudio: Promise<void> | null;
  _prevAgentOnline: boolean | null;
}

/** Equal plain data (arrays and plain objects); everything else by identity,
 *  so promises, functions and class instances are never conflated. */
function sameData(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  const plain = (v: unknown) => Array.isArray(v) || (v !== null && typeof v === "object" && Object.getPrototypeOf(v) === Object.prototype);
  if (!plain(a) || !plain(b)) return false;
  return JSON.stringify(a) === JSON.stringify(b);
}

type Partialish = Partial<OttomanStore> | ((s: OttomanStore) => Partial<OttomanStore>);

export const useStore = create<OttomanStore>((rawSet, get) => {
  const remembered = loadDesktopSnapshot();
  // Polling re-fetches the same data every few seconds. Drop fields whose value
  // didn't change (keeping the old references) so an unchanged poll notifies
  // nobody, instead of re-rendering the whole remote - trackpad and keyboard
  // included - several times per cycle while a finger is on the screen.
  const set = (partial: Partialish) => {
    const current = get();
    const next = typeof partial === "function" ? partial(current) : partial;
    const changed: Partial<OttomanStore> = {};
    let any = false;
    for (const key of Object.keys(next) as (keyof OttomanStore)[]) {
      if (!sameData(current[key], next[key])) {
        (changed as Record<string, unknown>)[key] = next[key];
        any = true;
      }
    }
    if (any) rawSet(changed);
  };
  return {
  // ── Auth ──────────────────────────────────────────────
  authed: null,

  checkAuth: async () => {
    try {
      const res = await client.default.checkAuth();
      set({ authed: res.authenticated ?? false });
    } catch {
      set({ authed: false });
    }
  },

  login: async (token: string) => {
    const data = await client.default.auth({ token: token.trim() });
    if (data.success) {
      client.request.config.TOKEN = token.trim();
      set({ authed: true });
    }
    return data;
  },

  logout: async () => {
    await client.default.logout();
    client.request.config.TOKEN = undefined;
    get().stopPolling();
    clearDesktopSnapshot();
    set({
      authed: false,
      agentStatus: "offline",
      agentInfo: null,
      layouts: [],
      currentLayout: "",
      pendingLayout: "",
      monitors: [],
    });
  },

  // ── Agent Status ──────────────────────────────────────
  agentStatus: "offline",
  agentInfo: null,
  agentLoading: false,

  // ── Layouts ───────────────────────────────────────────
  layouts: remembered.layouts,
  currentLayout: remembered.currentLayout,
  pendingLayout: "",
  layoutsLoading: false,
  layoutsError: null,
  switching: false,
  layoutNotice: null,

  // ── Monitors ──────────────────────────────────────────
  monitors: remembered.monitors,
  monitorsLoading: false,
  monitorsError: null,

  // ── Audio ─────────────────────────────────────────────
  audioSinks: [],
  audioLoading: false,
  audioError: null,

  // ── Refresh key ───────────────────────────────────────
  refreshKey: 0,

  // ── Internal ──────────────────────────────────────────
  _pollTimer: null,
  _inflightAgentStatus: null,
  _inflightLayouts: null,
  _inflightMonitors: null,
  _inflightAudio: null,
  _prevAgentOnline: null,

  // ── Fetch Actions ─────────────────────────────────────

  fetchAgentStatus: async (silent: boolean) => {
    if (get()._inflightAgentStatus) return get()._inflightAgentStatus!;

    if (!silent) set({ agentLoading: true });

    const promise = (async () => {
      try {
        const data = await client.default.getAgentStatus();
        const wasOnline = get()._prevAgentOnline;
        set({
          agentInfo: data,
          agentStatus: "online",
          _prevAgentOnline: true,
        });

        // Agent just came online — refresh layouts and monitors
        if (wasOnline === false) {
          void get().fetchLayouts(true);
          void get().fetchMonitors(true);
        }
      } catch {
        const { agentStatus } = get();
        // Preserve transitional states (waking/shutting_down), otherwise set offline
        if (agentStatus !== "waking" && agentStatus !== "shutting_down") {
          set({ agentStatus: "offline" });
        }
        set({ _prevAgentOnline: false });
      } finally {
        set({ agentLoading: false, _inflightAgentStatus: null });
      }
    })();

    set({ _inflightAgentStatus: promise });
    return promise;
  },

  fetchLayouts: async (silent: boolean) => {
    if (get()._inflightLayouts) return get()._inflightLayouts!;

    if (!silent) set({ layoutsLoading: true });

    const promise = (async () => {
      try {
        const data = await client.default.getLayouts();
        set({
          layouts: sortedLayouts(data.layouts),
          currentLayout: data.current_layout ?? "",
          // The controller serves its mirrored copy while the desktop is off,
          // so this list (and the queued choice) survives the machine going
          // down - which is exactly when you pick where it comes back up.
          pendingLayout: data.pending_layout ?? "",
          layoutsError: null,
        });
      } catch {
        set({ layoutsError: "Layouts unavailable — the desktop may be offline." });
      } finally {
        set({ layoutsLoading: false, _inflightLayouts: null });
      }
    })();

    set({ _inflightLayouts: promise });
    return promise;
  },

  fetchMonitors: async (silent: boolean) => {
    if (get()._inflightMonitors) return get()._inflightMonitors!;

    if (!silent) set({ monitorsLoading: true });

    const promise = (async () => {
      try {
        const data = await client.default.getMonitors();
        set({
          monitors: sortedMonitors(data),
          monitorsError: null,
        });
      } catch {
        set({ monitorsError: "Monitors unavailable — the desktop may be offline." });
      } finally {
        set({ monitorsLoading: false, _inflightMonitors: null });
      }
    })();

    set({ _inflightMonitors: promise });
    return promise;
  },

  fetchAudioSinks: async (silent: boolean) => {
    if (get()._inflightAudio) return get()._inflightAudio!;

    if (!silent) set({ audioLoading: true });

    const promise = (async () => {
      try {
        const data = await client.default.getAudioSinks();
        set({ audioSinks: data, audioError: null });
      } catch {
        set({ audioError: "Failed to load audio sinks" });
      } finally {
        set({ audioLoading: false, _inflightAudio: null });
      }
    })();

    set({ _inflightAudio: promise });
    return promise;
  },

  refreshAll: async (silent: boolean) => {
    // An explicit refresh also retries the trackpad socket; background polls
    // must not, or every poll would churn the connection state.
    if (!silent) set((s) => ({ refreshKey: s.refreshKey + 1 }));
    await Promise.allSettled([
      get().fetchAgentStatus(silent),
      get().fetchLayouts(silent),
      get().fetchMonitors(silent),
      get().fetchAudioSinks(silent),
    ]);
  },

  // ── Polling ───────────────────────────────────────────

  startPolling: () => {
    if (get()._pollTimer) return;
    const timer = setInterval(() => {
      void get().refreshAll(true);
    }, 3000);
    set({ _pollTimer: timer });
  },

  stopPolling: () => {
    const timer = get()._pollTimer;
    if (timer) {
      clearInterval(timer);
      set({ _pollTimer: null });
    }
  },

  // ── Layout Actions ────────────────────────────────────

  // Re-applying the layout that's already selected is allowed on purpose: if the
  // display server's state has drifted from what's actually on screen, tapping
  // the current layout is how you force them back into sync.
  switchLayout: async (id: string) => {
    if (get().switching) return;
    const wasCurrent = get().currentLayout === id;
    set({ switching: true, layoutNotice: null });
    try {
      const data = await client.default.switchLayout({ layout: id });
      if (data.queued) {
        // The desktop was unreachable, so the controller is holding the choice
        // for when it comes up. Leave currentLayout alone: nothing has changed
        // on a machine that isn't running.
        set({
          pendingLayout: id,
          layoutNotice: {
            kind: "ok",
            text: data.message || "Queued — will switch when the desktop comes up",
          },
        });
      } else if (data.success) {
        set({ currentLayout: data.current_layout ?? "" });
        set({ layoutNotice: noticeForOutcome(data.outcome, data.message, wasCurrent) });
        void get().refreshAll(false);
      } else {
        set({ layoutNotice: { kind: "warn", text: data.message || "Switch failed" } });
      }
    } catch (e) {
      set({
        layoutNotice: {
          kind: "warn",
          text: describeApiError(e, "Switch failed"),
        },
      });
    } finally {
      set({ switching: false });
    }
  },

  dismissLayoutNotice: () => set({ layoutNotice: null }),

  removeLayout: async (id: string) => {
    if (!confirm("Are you sure you want to delete this layout?")) return;
    try {
      const data = await client.default.removeLayout({ layout: id });
      if (data.success) {
        void get().fetchLayouts(false);
      } else {
        alert(data.message || "Failed to remove layout");
      }
    } catch (e) {
      alert(e instanceof Error ? e.message : "Failed to remove layout");
    }
  },

  saveCurrentLayout: async (name: string, emoji: string) => {
    try {
      const data = await client.default.saveCurrentLayout({ name, emoji });
      if (data.success) {
        void get().fetchLayouts(false);
      } else {
        alert(data.message || "Failed to save layout");
      }
    } catch (e) {
      alert(e instanceof Error ? e.message : "Failed to save layout");
    }
  },

  updateLayout: async (id, changes) => {
    // Optimistic local update so the edited card settles immediately; a
    // failure re-fetches to reconcile.
    set((s) => ({
      layouts: s.layouts.map((l) =>
        l.id === id
          ? {
              ...l,
              ...(changes.name !== undefined ? { name: changes.name } : {}),
              ...(changes.emoji !== undefined ? { emoji: changes.emoji } : {}),
              ...(changes.aliases !== undefined ? { aliases: changes.aliases } : {}),
            }
          : l,
      ),
    }));
    try {
      const { captureMonitors, ...meta } = changes;
      const data = await client.default.updateLayout({
        id,
        ...meta,
        ...(captureMonitors ? { capture_monitors: true } : {}),
      });
      if (data.success) {
        void get().fetchLayouts(true);
        return true;
      }
      alert(data.message || "Failed to update layout");
      void get().fetchLayouts(true);
      return false;
    } catch (e) {
      // The generated client throws ApiError with a generic message but keeps the
      // server's ErrorResponse in `.body` — surface that (e.g. an alias conflict).
      const body = (e as { body?: { error?: string } })?.body;
      alert(body?.error || (e instanceof Error ? e.message : "Failed to update layout"));
      void get().fetchLayouts(true);
      return false;
    }
  },

  saveLayoutEdits: async (id, edits) => {
    try {
      const data = await client.default.updateLayout({ id, ...edits });
      if (!data.success) return data.message || "The layout could not be saved.";
      if (data.layout) {
        const saved = data.layout;
        set((s) => ({ layouts: s.layouts.map((l) => (l.id === id ? saved : l)) }));
      }
      void get().fetchLayouts(true);
      return null;
    } catch (e) {
      const body = (e as { body?: { error?: string } })?.body;
      return body?.error || (e instanceof Error ? e.message : "The layout could not be saved.");
    }
  },

  // ── Power Actions ─────────────────────────────────────

  wake: async (target?: "linux" | "windows") => {
    try {
      const data = await client.default.wake(target ? { target } : undefined);
      if (data.success) {
        set({ agentStatus: "waking" });
      } else {
        alert("Failed: " + data.message);
      }
    } catch {
      alert("Failed to send wake packet");
    }
  },

  shutdown: async () => {
    try {
      const data = await client.default.shutdown();
      if (data.success) {
        set({ agentStatus: "shutting_down" });
      } else {
        alert("Failed: " + data.message);
      }
    } catch {
      alert("Failed to send shutdown command");
    }
  },

  reboot: async (target: "linux" | "windows") => {
    try {
      const data = await client.default.boot({ target });
      if (data.success) {
        set({ agentStatus: "shutting_down" });
      } else {
        alert("Failed: " + data.message);
      }
    } catch (e) {
      alert(e instanceof Error ? e.message : "Failed to send reboot command");
    }
  },

  // ── Audio Actions ─────────────────────────────────────

  setSinkVolume: async (name: string, volume: number) => {
    // The slider owns the optimistic value. Keep the store authoritative so
    // that a local update cannot masquerade as a device acknowledgement.
    try {
      await client.default.setAudioVolume({ name, volume });
    } catch {
      void get().fetchAudioSinks(true);
    }
  },

  setSinkMute: async (name: string, muted: boolean) => {
    set((s) => ({
      audioSinks: s.audioSinks.map((k) => (k.name === name ? { ...k, muted } : k)),
    }));
    try {
      await client.default.setAudioVolume({ name, muted });
    } catch {
      void get().fetchAudioSinks(true);
    }
  },

  setSinkDefault: async (name: string) => {
    set((s) => ({
      audioSinks: s.audioSinks.map((k) => ({ ...k, default: k.name === name })),
    }));
    try {
      await client.default.setAudioVolume({ name, default: true });
      void get().fetchAudioSinks(true);
    } catch {
      void get().fetchAudioSinks(true);
    }
  },

  // ── Monitor Control Actions ───────────────────────────

  setMonitorBrightness: async (edid: string, brightness: number) => {
    // Optimistic update so the slider stays responsive.
    set((s) => ({
      monitors: s.monitors.map((m) => (m.edid === edid ? { ...m, brightness } : m)),
    }));
    try {
      await client.default.setMonitorBrightness({ edid, brightness });
    } catch {
      void get().fetchMonitors(true);
    }
  },

  setMonitorPower: async (edid: string, on: boolean) => {
    try {
      await client.default.setMonitorPower({ edid, on });
    } catch (e) {
      alert(e instanceof Error ? e.message : "Failed to set monitor power");
    }
  },

  // probeMonitorPower reports whether a monitor currently answers its control
  // backend (true ≈ powered on). Used to confirm a power toggle by polling.
  probeMonitorPower: async (edid: string) => {
    try {
      const res = await client.default.getMonitorPowerState({ edid });
      return res.responding ?? false;
    } catch {
      return false;
    }
  },

  saveMonitorSettings: async (settings: MonitorSettingsRequest) => {
    try {
      await client.default.setMonitorSettings(settings);
      // Re-fetch so capabilities/backend/tv reflect the saved change.
      await get().fetchMonitors(true);
      return true;
    } catch (e) {
      alert(e instanceof Error ? e.message : "Failed to save monitor settings");
      return false;
    }
  },

  setMonitorVolume: async (edid: string, volume: number) => {
    // Leave volume reconciliation to device reads; the slider updates locally.
    try {
      await client.default.setMonitorVolume({ edid, volume });
    } catch {
      void get().fetchMonitors(true);
    }
  },

  setMonitorMute: async (edid: string, muted: boolean) => {
    patchTVState(set, edid, { muted });
    try {
      await client.default.setMonitorVolume({ edid, muted });
    } catch {
      void get().fetchMonitors(true);
    }
  },

  pairMonitor: async (edid: string) => {
    try {
      const data = await client.default.pairMonitor({ edid });
      if (data.success) {
        alert(data.message || "Pairing started — accept the prompt on the TV.");
        void get().fetchMonitors(true);
      } else {
        alert(data.message || "Pairing failed");
      }
    } catch (e) {
      alert(e instanceof Error ? e.message : "Failed to start pairing");
    }
  },
  };
});

// patchTVState optimistically merges fields into one monitor's tv_state, so
// sliders track the pointer without waiting for the next poll.
function patchTVState(
  set: (fn: (s: { monitors: Monitor[] }) => { monitors: Monitor[] }) => void,
  edid: string,
  patch: Partial<NonNullable<Monitor["tv_state"]>>,
) {
  set((s) => ({
    monitors: s.monitors.map((m) =>
      m.edid === edid && m.tv_state ? { ...m, tv_state: { ...m.tv_state, ...patch } } : m,
    ),
  }));
}

// Remember the desktop for the next time the remote opens. A failed or empty
// fetch never replaces what is known.
useStore.subscribe((state, previous) => {
  if (state.monitors === previous.monitors && state.layouts === previous.layouts && state.currentLayout === previous.currentLayout) return;
  if (!state.authed || (!state.monitors.length && !state.layouts.length)) return;
  saveDesktopSnapshot(state);
});
