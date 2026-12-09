import { describe, expect, test } from "bun:test";
import type { LayoutMonitor } from "../src/api";
import { arrangementProblem, normalized, settleOnDrop, snapWhileDragging, touches } from "../src/layoutGeometry";

const mon = (name: string, x: number, y: number, w = 1920, h = 1080, extra: Partial<LayoutMonitor> = {}): LayoutMonitor => ({
  name, edid: name, port: name, width: w, height: h, refresh_rate: 60, scale: 1, primary: false, position_x: x, position_y: y, ...extra,
});

describe("layout geometry", () => {
  test("touching needs a shared edge segment, not just a corner", () => {
    expect(touches({ x: 0, y: 0, w: 10, h: 10 }, { x: 10, y: 5, w: 10, h: 10 })).toBe(true);
    expect(touches({ x: 0, y: 0, w: 10, h: 10 }, { x: 10, y: 10, w: 10, h: 10 })).toBe(false);
  });

  test("reports overlaps, detached displays and a missing primary", () => {
    expect(arrangementProblem([mon("A", 0, 0, 1920, 1080, { primary: true }), mon("B", 1000, 0)])).toContain("overlap");
    expect(arrangementProblem([mon("A", 0, 0, 1920, 1080, { primary: true }), mon("B", 3000, 0)])).toContain("must touch");
    expect(arrangementProblem([mon("A", 0, 0), mon("B", 1920, 0)])).toContain("primary");
    expect(arrangementProblem([mon("A", 0, 0, 1920, 1080, { primary: true }), mon("B", 1920, 0)])).toBeNull();
  });

  test("scaled displays occupy their logical size", () => {
    const tv = mon("TV", 1920, 0, 3840, 2160, { scale: 2, primary: true });
    expect(arrangementProblem([mon("A", 0, 0), tv])).toBeNull();
  });

  test("snaps to a nearby edge while dragging", () => {
    expect(snapWhileDragging({ x: 1930, y: 12, w: 100, h: 100 }, [{ x: 0, y: 0, w: 1920, h: 1080 }], 20)).toEqual({ x: 1920, y: 0 });
  });

  test("a dropped display that floats free settles flush against its neighbour", () => {
    const p = settleOnDrop({ x: 2100, y: 100, w: 1920, h: 1080 }, [{ x: 0, y: 0, w: 1920, h: 1080 }]);
    expect(p).toEqual({ x: 1920, y: 100 });
  });

  test("normalises to the origin", () => {
    const out = normalized([mon("A", -1920, 360), mon("B", 0, 0)]);
    expect(out.map((m) => [m.position_x, m.position_y])).toEqual([[0, 360], [1920, 0]]);
  });
});
