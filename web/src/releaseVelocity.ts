/** Release velocity for flick gestures, from recent samples only.
 *
 *  Touch screens send no move events while a finger rests, so "the speed of
 *  the last move" stays high after the finger has stopped: lifting moments
 *  later then coasted at full speed, as if still dragging. This measures the
 *  distance covered over the last `windowMs` up to the moment of release, so a
 *  pause before lifting brings the velocity to (near) zero. */
export class ReleaseVelocity {
  private samples: { t: number; x: number; y: number }[] = [];
  constructor(private windowMs = 80, private stillMs = 32) {}
  reset() { this.samples = []; }
  /** Record the gesture's cumulative position (any consistent units). */
  add(t: number, x: number, y: number) {
    this.samples.push({ t, x, y });
    const cutoff = t - this.windowMs * 2;
    while (this.samples.length > 2 && this.samples[0].t < cutoff) this.samples.shift();
  }
  /** Units per millisecond at time `now` (the release). */
  velocity(now: number): { x: number; y: number } {
    // Held still before lifting: no coast at all. Averaging over the window
    // would otherwise still coast at a fraction of the earlier speed - a small
    // late lurch after the finger had visibly stopped.
    if (!this.samples.length || now - this.samples[this.samples.length - 1].t > this.stillMs) return { x: 0, y: 0 };
    const recent = this.samples.filter((s) => s.t >= now - this.windowMs);
    if (recent.length < 2) return { x: 0, y: 0 };
    const first = recent[0], last = recent[recent.length - 1];
    const dt = Math.max(16, now - first.t);
    return { x: (last.x - first.x) / dt, y: (last.y - first.y) / dt };
  }
}
