import type { TrackpadMessage } from "./api";

export interface ConnectionState {
  connected: boolean;
  connecting: boolean;
}

// One owner for the socket and its retry timer. Disposal detaches handlers
// before closing, so a late close event cannot resurrect an old session.
export function createTrackpadConnection(
  url: string,
  onState: (state: ConnectionState) => void,
  onMessage: (message: TrackpadMessage) => void,
) {
  let socket: WebSocket | null = null;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;
  let connected = false;
  let suspended = document.visibilityState === "hidden";
  let handshake: ReturnType<typeof setTimeout> | undefined;
  let failures = 0;
  // Retry quickly at first: a dropped socket after the phone wakes or changes
  // network usually reconnects at once, so a flat 3s wait read as "stuck".
  const retryDelay = () => [250, 1000, 2000][Math.min(failures, 2)] + (failures > 2 ? 1000 : 0);

  const closeSocket = () => {
    clearTimeout(handshake);
    handshake = undefined;
    if (!socket) return;
    socket.onclose = null;
    socket.onmessage = null;
    socket.close();
    socket = null;
  };

  const connect = () => {
    if (disposed || connected) return;
    if (retry === undefined && socket &&
      (socket.readyState === WebSocket.CONNECTING || socket.readyState === WebSocket.OPEN)) return;
    clearTimeout(retry);
    retry = undefined;
    closeSocket();
    onState({ connected: false, connecting: true });
    const current = new WebSocket(url);
    socket = current;
    const failed = () => {
      if (disposed || socket !== current) return;
      clearTimeout(handshake);
      handshake = undefined;
      connected = false;
      onState({ connected: false, connecting: false });
      retry = setTimeout(connect, retryDelay());
      failures++;
    };
    current.onclose = failed;
    // A handshake that never completes (half-open connection after resume, a
    // proxy waiting on an unreachable agent) fires no close event for a long
    // time. Give up and retry rather than showing "Connecting" indefinitely.
    handshake = setTimeout(() => {
      if (connected || socket !== current) return;
      current.onclose = null;
      current.onmessage = null;
      current.close();
      failed();
    }, 5000);
    current.onmessage = (event) => {
      if (disposed || socket !== current) return;
      let message: TrackpadMessage;
      try {
        message = JSON.parse(event.data as string) as TrackpadMessage;
        if (!message || typeof message !== "object") return;
      } catch {
        return;
      }
      // An agent message, rather than just the proxy handshake, proves it is live.
      if (!connected) {
        connected = true;
        failures = 0;
        clearTimeout(handshake);
        handshake = undefined;
        onState({ connected: true, connecting: false });
      }
      // Wi-Fi keepalive from the agent (keeps the phone's radio awake while
      // sending input); nothing to render.
      if ((message as { type: string }).type === "keepalive") return;
      onMessage(message);
    };
  };

  const suspend = () => { suspended = true; };
  const resume = () => {
    if (document.visibilityState === "hidden") return;
    if (suspended) {
      // A suspended page can retain an apparently open but dead socket.
      suspended = false;
      connected = false;
      closeSocket();
    }
    connect();
  };
  const visibilityChanged = () => {
    if (document.visibilityState === "hidden") suspend();
    else resume();
  };
  const pageShown = (event: PageTransitionEvent) => {
    if (event.persisted) resume();
  };
  document.addEventListener("visibilitychange", visibilityChanged);
  window.addEventListener("pagehide", suspend);
  window.addEventListener("pageshow", pageShown);
  window.addEventListener("online", resume);

  // Schedule the initial connection so creating the owner has no synchronous
  // React state updates. Cleanup also cancels this during StrictMode's probe.
  retry = setTimeout(connect, 0);
  return {
    reconnect: connect,
    send(message: TrackpadMessage) {
      if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message));
    },
    dispose() {
      disposed = true;
      document.removeEventListener("visibilitychange", visibilityChanged);
      window.removeEventListener("pagehide", suspend);
      window.removeEventListener("pageshow", pageShown);
      window.removeEventListener("online", resume);
      clearTimeout(retry);
      closeSocket();
    },
  };
}
