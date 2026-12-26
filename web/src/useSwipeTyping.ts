import { useEffect, useRef, useState } from "react";
import type { KeyPositions, Point } from "./swipeTyping";

/** A quick tap can slide a little under a moving thumb. Up to this far from
 *  where it landed (in key widths), and this briefly, it is still a tap. */
const SLIP_WIDTHS = 1.2;
const SLIP_MS = 150;

export function useSwipeTyping(enabled: boolean, holdDelay: number, context: number, onWord: (word: string, previous?: string) => void) {
  const decoder = useRef<typeof import("./swipeDictionary").decodeSwipe | null>(null);
  const gesture = useRef<{ pointer: number; context: number; start: number; points: Point[]; keys: KeyPositions; active: boolean; reach: number } | null>(null);
  const previousWord = useRef({ word: "", context });
  const consumed = useRef(new Set<number>());
  const displayTrail = useRef<(Point & { time: number })[]>([]);
  const [active, setActive] = useState(false);
  const [trail, setTrail] = useState<(Point & { opacity: number })[]>([]);
  const [suggestions, setSuggestions] = useState<{ context: number; words: string[] }>({ context, words: [] });
  const candidates = suggestions.context === context ? suggestions.words : [];
  const [ready, setReady] = useState(false);
  useEffect(() => {
    if (!enabled) return;
    let disposed = false;
    void import("./swipeDictionary").then((module) => {
      if (disposed) return;
      decoder.current = module.decodeSwipe;
      setReady(true);
    }).catch(() => { /* Tap typing remains available if the dictionary cannot load. */ });
    return () => { disposed = true; };
  }, [enabled]);

  useEffect(() => {
    let frame: number;
    const paint = () => {
      const now = performance.now();
      displayTrail.current = displayTrail.current.filter((point) => now - point.time < 240);
      setTrail(displayTrail.current.map((point) => ({ ...point, opacity: Math.max(0, 1 - (now - point.time) / 240) })));
      if (active || displayTrail.current.length) frame = requestAnimationFrame(paint);
    };
    frame = requestAnimationFrame(paint);
    return () => cancelAnimationFrame(frame);
  }, [active]);

  const clear = () => { setSuggestions({ context, words: [] }); previousWord.current = { context, word: "" }; };
  const stop = () => { gesture.current = null; setActive(false); };
  const point = (event: React.PointerEvent<HTMLDivElement>) => {
    const box = event.currentTarget.getBoundingClientRect();
    return { x: event.clientX - box.left, y: event.clientY - box.top };
  };
  // End the current gesture, typing its word if it was a glide. A slipped tap
  // is handed back to its key instead: swallowing it lost the letter.
  const complete = () => {
    const current = gesture.current;
    if (!current) return;
    if (current.active) {
      const valid = enabled && current.context === context;
      const brief = performance.now() - current.start < SLIP_MS;
      const words = valid && !(brief && current.reach < SLIP_WIDTHS) ? decoder.current?.(current.points, current.keys) ?? [] : [];
      if (words[0]) {
        setSuggestions({ context, words });
        onWord(words[0]);
        previousWord.current = { context, word: words[0] };
      } else if (current.reach < SLIP_WIDTHS) {
        consumed.current.delete(current.pointer);
        displayTrail.current = [];
      }
    }
    stop();
  };
  return {
    active, trail, candidates, ready, clear,
    /** Another finger landed: settle what the first one was typing. */
    interrupt: complete,
    suppressTap: (pointerId: number) => {
      const suppressed = consumed.current.has(pointerId);
      consumed.current.delete(pointerId);
      return suppressed;
    },
    select(word: string) {
      onWord(word, previousWord.current.context === context ? previousWord.current.word : undefined);
      previousWord.current = { context, word };
    },
    handlers: {
      onPointerDownCapture(event: React.PointerEvent<HTMLDivElement>) {
        consumed.current.delete(event.pointerId);
        // Overlapping thumbs mean tap typing, not a one-finger glide.
        if (!event.isPrimary) { stop(); return; }
        if (!enabled || !decoder.current || !event.isPrimary) return;
        const target = event.target as HTMLElement;
        if (!target.closest("[data-letter]")) return;
        const box = event.currentTarget.getBoundingClientRect();
        const keys: KeyPositions = {};
        event.currentTarget.querySelectorAll<HTMLElement>("[data-letter]").forEach((key) => {
          const rect = key.getBoundingClientRect();
          keys[key.dataset.letter!] = { x: rect.x + rect.width / 2 - box.x, y: rect.y + rect.height / 2 - box.y };
        });
        gesture.current = { pointer: event.pointerId, context, start: performance.now(), points: [point(event)], keys, active: false, reach: 0 };
        event.preventDefault();
      },
      onPointerMoveCapture(event: React.PointerEvent<HTMLDivElement>) {
        const current = gesture.current;
        if (!current || current.pointer !== event.pointerId) return;
        if (!current.active && (!enabled || current.context !== context)) {
          // A desktop echo may arrive while the next tap is held. Only an
          // activated glide owns the pointer's tap; its id is already consumed,
          // and is still tracked so lifting can tell it from a slipped tap.
          stop();
          return;
        }
        const next = point(event);
        const first = current.points[0];
        const width = Math.abs(current.keys.q.x - current.keys.w.x);
        current.reach = Math.max(current.reach, Math.hypot(next.x - first.x, next.y - first.y) / width);
        if (!current.active) {
          if (performance.now() - current.start >= holdDelay) { gesture.current = null; return; }
          if (Math.hypot(next.x - first.x, next.y - first.y) < width * 0.7) return;
          current.active = true;
          consumed.current.add(event.pointerId);
          displayTrail.current = [{ ...first, time: performance.now() }];
          setActive(true);
          clear();
        }
        event.preventDefault();
        const last = current.points[current.points.length - 1];
        if (Math.hypot(next.x - last.x, next.y - last.y) > 2) {
          current.points.push(next);
          // Bound work for a very long gesture without dropping its first point.
          if (current.points.length > 300) current.points = current.points.filter((_, index) => index % 2 === 0);
          displayTrail.current.push({ ...next, time: performance.now() });
        }
      },
      onPointerUpCapture(event: React.PointerEvent<HTMLDivElement>) {
        const current = gesture.current;
        if (!current || current.pointer !== event.pointerId) return;
        if (current.active) current.points.push(point(event));
        complete();
      },
      onPointerCancelCapture(event: React.PointerEvent<HTMLDivElement>) {
        consumed.current.delete(event.pointerId);
        displayTrail.current = [];
        stop();
      },
    },
  };
}
