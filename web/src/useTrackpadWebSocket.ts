import { useState, useEffect, useCallback, useRef } from "react";
import { flushSync } from "react-dom";
import type { TrackpadMessage, TrackpadMessageTextContext } from "./api";
import { createTrackpadConnection, type ConnectionState } from "./trackpadConnection";

export function useTrackpadWebSocket(authed: boolean, refreshKey: number) {
  const [textContext, setTextContext] = useState<TrackpadMessageTextContext | null>(null);
  const [state, setState] = useState<ConnectionState>({ connected: false, connecting: false });
  const [cursorPos, setCursorPos] = useState<{ x: number; y: number } | null>(null);
  // Wayland's uinput backend injects input but cannot query cursor position.
  const [cursorSupported, setCursorSupported] = useState(true);
  const connectionRef = useRef<ReturnType<typeof createTrackpadConnection> | null>(null);

  useEffect(() => {
    if (!authed) return;
    const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
    const connection = createTrackpadConnection(
      `${protocol}//${window.location.host}/api/trackpad`,
      (next) => {
        setState(next);
        if (!next.connected) { setCursorPos(null); setTextContext(null); }
      },
      (message) => {
        if (message.type === "textcontext") {
          // Commit each one on its own. Messages that arrive together would be
          // batched into the last, losing the acknowledgment of a typed letter -
          // and with it every letter queued behind.
          flushSync(() => setTextContext(message));
        } else if (message.type === "mousepositionupdate") {
          setCursorSupported(true);
          setCursorPos({ x: message.x ?? 0, y: message.y ?? 0 });
        } else if (message.type === "connected") {
          setCursorSupported(false);
          setCursorPos(null);
        }
      },
    );
    connectionRef.current = connection;
    return () => {
      connection.dispose();
      setTextContext(null);
      connectionRef.current = null;
    };
  }, [authed]);

  useEffect(() => {
    connectionRef.current?.reconnect();
  }, [refreshKey]);

  const send = useCallback((message: TrackpadMessage) => {
    if (message.type === "textwatch") setTextContext(null);
    // Phone-clock timestamp, so the agent's input diagnostics can tell a phone
    // that stopped sending from a network that delayed what it sent.
    if (message.type === "mousemoverel" || message.type === "mousescroll") {
      connectionRef.current?.send({ ...message, t: Math.round(performance.now()) } as unknown as TrackpadMessage);
      return;
    }
    connectionRef.current?.send(message);
  }, []);

  // Report main-thread stalls (a frame taking over 50ms) to the agent's input
  // diagnostics, noting whether a finger was down at the time.
  useEffect(() => {
    if (!authed) return;
    let frame = 0, last = performance.now(), touching = 0;
    const down = (e: TouchEvent) => { touching = e.touches?.length ?? 0; };
    document.addEventListener("touchstart", down, { passive: true, capture: true });
    document.addEventListener("touchend", down, { passive: true, capture: true });
    document.addEventListener("touchcancel", down, { passive: true, capture: true });
    const loop = (now: number) => {
      const gap = now - last;
      last = now;
      if (gap > 50 && document.visibilityState === "visible") {
        connectionRef.current?.send({ type: "debug", kind: "stall", ms: Math.round(gap), touching, t: Math.round(now) } as unknown as TrackpadMessage);
      }
      frame = requestAnimationFrame(loop);
    };
    frame = requestAnimationFrame(loop);
    const visible = () => { last = performance.now(); };
    document.addEventListener("visibilitychange", visible);
    return () => {
      cancelAnimationFrame(frame);
      document.removeEventListener("visibilitychange", visible);
      document.removeEventListener("touchstart", down, { capture: true });
      document.removeEventListener("touchend", down, { capture: true });
      document.removeEventListener("touchcancel", down, { capture: true });
    };
  }, [authed]);

  return {
    textContext: authed ? textContext : null,
    connected: authed && state.connected,
    connecting: authed && state.connecting,
    cursorPos: authed ? cursorPos : null,
    cursorSupported,
    send,
  };
}
