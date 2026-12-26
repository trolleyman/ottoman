import { useEffect, useRef, useState } from "react";
import { X } from "lucide-react";
import { ActionKey } from "./KeyboardKeys";
import { ImagePasteButton } from "./ImagePasteButton";

export function ClipboardActions({ connected, onPaste, onCopy }: { connected: boolean; onPaste: () => void; onCopy: () => void }) {
  const [mode, setMode] = useState<"paste" | "copy" | null>(null);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const request = useRef<AbortController | null>(null);
  const online = useRef(connected);
  const input = useRef<HTMLTextAreaElement>(null);
  const dialog = useRef<HTMLDivElement>(null);
  useEffect(() => { online.current = connected; if (!connected) request.current?.abort(); }, [connected]);
  useEffect(() => () => request.current?.abort(), []);
  useEffect(() => {
    if (!mode) return;
    const previous = document.activeElement;
    input.current?.focus();
    return () => { if (previous instanceof HTMLElement && previous.isConnected) previous.focus(); };
  }, [mode]);
  const close = () => { request.current?.abort(); setMode(null); setText(""); setMessage(""); setBusy(false); };
  /** One request to the PC clipboard. Null when it failed: the message says why. */
  const transfer = async (direction: "copy" | "paste", value = ""): Promise<string | null> => {
    if (!online.current) return null;
    if (new TextEncoder().encode(value).length > 1048576) { setMessage("Clipboard text is too large."); return null; }
    const operation = new AbortController(); request.current?.abort(); request.current = operation;
    setBusy(true); setMessage("");
    const timeout = window.setTimeout(() => operation.abort(), 12000);
    try {
      const response = await fetch("/api/clipboard/text", { method: direction === "copy" ? "GET" : "POST", headers: { "Content-Type": "text/plain; charset=utf-8" }, body: direction === "paste" ? value : undefined, signal: operation.signal, cache: "no-store" });
      const result = await response.text();
      if (!response.ok) throw Error(result || "Clipboard unavailable.");
      return operation.signal.aborted || !online.current ? null : result;
    } catch (error) {
      if (!operation.signal.aborted && online.current) setMessage(error instanceof Error ? error.message : "Clipboard unavailable.");
      else if (online.current) setMessage("Clipboard request timed out.");
      return null;
    } finally { clearTimeout(timeout); if (request.current === operation) setBusy(false); }
  };
  const pasteText = async (value: string) => {
    if (await transfer("paste", value) !== null) { close(); onPaste(); }
  };
  // Both actions finish in one tap. The dialog is only for browsers that give
  // the page no clipboard access, where the text has to be moved by hand.
  const paste = async () => {
    setMessage("");
    if (!navigator.clipboard?.readText) { setText(""); setMode("paste"); return; }
    let value: string;
    try { value = await navigator.clipboard.readText(); }
    catch { setMessage("The phone didn't allow pasting. Tap Paste from phone again, then allow it."); return; }
    if (!online.current) return;
    if (!value) { setMessage("There's no text on the phone's clipboard."); return; }
    await pasteText(value);
  };
  const copy = async () => {
    const pending = transfer("copy").then((value) => {
      if (value === "") setMessage("PC clipboard is empty.");
      return value;
    });
    try {
      if (navigator.clipboard?.write && typeof ClipboardItem !== "undefined") {
        // iOS only accepts a write begun during the tap, so start it now and
        // supply the text when it arrives. Rejecting leaves the phone's
        // clipboard as it was.
        const blob = pending.then((value) => {
          if (!value) throw Error("Nothing to copy");
          return new Blob([value], { type: "text/plain" });
        });
        await navigator.clipboard.write([new ClipboardItem({ "text/plain": blob })]);
      } else {
        const value = await pending;
        if (!value) return;
        await navigator.clipboard.writeText(value);
      }
      onCopy();
    } catch {
      const value = await pending;
      if (value) { setText(value); setMode("copy"); }
    }
  };
  return <>
    <ImagePasteButton connected={connected} onPaste={onPaste} />
    <ActionKey type="button" disabled={!connected || busy} className="clipboard-choice" onPress={() => void paste()}>Paste from phone</ActionKey>
    <ActionKey type="button" disabled={!connected || busy} className="clipboard-choice" onPress={() => void copy()}>Copy from PC</ActionKey>
    {!mode && message && <span className="clipboard-feedback" role="alert">{message}</span>}
    {mode && <div ref={dialog} role="dialog" aria-modal="true" aria-label={mode === "copy" ? "PC clipboard" : "Paste from phone"} className="keyboard-clipboard-dialog" onKeyDown={e => {
      if (e.key === "Escape") { e.preventDefault(); close(); }
      if (e.key === "Tab") {
        const items = Array.from(dialog.current!.querySelectorAll<HTMLElement>('button:not(:disabled),textarea'));
        if (e.shiftKey && document.activeElement === items[0]) { e.preventDefault(); items.at(-1)?.focus(); }
        else if (!e.shiftKey && document.activeElement === items.at(-1)) { e.preventDefault(); items[0]?.focus(); }
      }
    }}>
      <header><span>{mode === "copy" ? "PC clipboard" : "Paste from phone"}</span><button aria-label="Close clipboard" onClick={close}><X /></button></header>
      <textarea ref={input} aria-label="Clipboard text" value={text} readOnly={mode === "copy"} onCopy={() => { if (mode === "copy") setTimeout(() => { close(); onCopy(); }, 0); }} onChange={e => setText(e.target.value)} placeholder="Touch and hold to paste" />
      {message && <p role="status">{message}</p>}
      <button className="clipboard-primary" disabled={busy || !connected || !text} onClick={() => {
        if (mode === "paste") void pasteText(text);
        else { void navigator.clipboard?.writeText(text).then(() => { close(); onCopy(); }).catch(() => { input.current?.select(); setMessage("Touch and hold to copy."); }); if (!navigator.clipboard) { input.current?.select(); setMessage("Touch and hold to copy."); } }
      }}>{busy ? "Sending…" : mode === "copy" ? "Copy to phone" : "Paste on PC"}</button>
    </div>}
  </>;
}
