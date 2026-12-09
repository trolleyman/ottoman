import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Power, RotateCcw, X } from "lucide-react";
import { useStore } from "./store";
import { PowerToggle } from "./PowerToggle";
import { useShallow } from "zustand/react/shallow";

export function ComputerPower() {
  const { agentStatus: status, agentInfo, wake, shutdown, reboot } = useStore(useShallow((s) => ({
    agentStatus: s.agentStatus, agentInfo: s.agentInfo, wake: s.wake, shutdown: s.shutdown, reboot: s.reboot,
  })));
  const [open, setOpen] = useState(false);
  const bootTarget = agentInfo?.os === "windows" ? "linux" : "windows";
  const bootLabel = bootTarget === "linux" ? "Linux" : "Windows";
  const [busy, setBusy] = useState(false);
  const trigger = useRef<HTMLSpanElement>(null);
  const popup = useRef<HTMLDivElement>(null);
  const online = status === "online";
  const offline = status === "offline";
  const pending = busy || (!online && !offline);
  useEffect(() => {
    if (!open) return;
    popup.current?.querySelector<HTMLButtonElement>("button")?.focus();
    const button = trigger.current?.querySelector("button");
    return () => button?.focus();
  }, [open]);
  const currentOS = agentInfo?.os === "windows" ? "windows" : "linux";
  const run = async (action: "shutdown" | "restart" | "switch" | "wake") => {
    if (pending || (action === "wake" ? !offline : !online)) return;
    setBusy(true);
    try {
      if (action === "wake") await wake("linux");
      else if (action === "shutdown") await shutdown();
      else await reboot(action === "restart" ? currentOS : bootTarget);
      setOpen(false);
    } finally { setBusy(false); }
  };
  return <>
    {/* Same switch as the TV. On wakes the PC; off opens the choices
        (shut down or restart) rather than acting on a single tap. Amber while
        the PC is booting or shutting down. */}
    <span ref={trigger} className="remote-pc-power" aria-haspopup="dialog" aria-expanded={open}>
      <PowerToggle
        label={status === "waking" ? "Computer turning on" : status === "shutting_down" ? "Computer shutting down" : "Computer power"}
        on={online || status === "waking"}
        loading={pending}
        disabled={!online && !offline}
        onChange={next => { if (next) void run("wake"); else setOpen(true); }}
      />
    </span>
    {open && createPortal(<div className="computer-power-overlay" onClick={event => { if (event.target === event.currentTarget && !busy) setOpen(false); }}>
      <div ref={popup} className="computer-power-dialog" role="dialog" aria-modal="true" aria-labelledby="computer-power-title" onKeyDown={event => {
        event.stopPropagation();
        if (event.key === "Escape" && !busy) { event.preventDefault(); setOpen(false); }
        if (event.key === "Tab") {
          const buttons = Array.from(popup.current!.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"));
          if (event.shiftKey && document.activeElement === buttons[0]) { event.preventDefault(); buttons.at(-1)?.focus(); }
          else if (!event.shiftKey && document.activeElement === buttons.at(-1)) { event.preventDefault(); buttons[0]?.focus(); }
        }
      }}>
        <header><h2 id="computer-power-title">{agentInfo?.hostname || "Computer"}</h2><button aria-label="Close computer power" disabled={busy} onClick={() => setOpen(false)}><X /></button></header>
        {online ? <><button className="computer-power-action computer-power-shutdown" disabled={pending} onClick={() => void run("shutdown")}><Power />Shut down</button>{currentOS === "linux" && <button className="computer-power-action" disabled={pending} onClick={() => void run("restart")}><RotateCcw />Restart</button>}<button className="computer-power-action" disabled={pending} onClick={() => void run("switch")}><RotateCcw />Restart to {bootLabel}</button></> : offline ? <button className="computer-power-action" disabled={pending} onClick={() => void run("wake")}><Power />Turn on</button> : <p role="status">{status === "waking" ? "Turning on…" : status === "shutting_down" ? "Shutting down…" : "Checking connection…"}</p>}
        <button className="computer-power-cancel" disabled={busy} onClick={() => setOpen(false)}>Cancel</button>
      </div>
    </div>, document.body)}
  </>;
}
