import { describe, expect, test } from "bun:test";
import { planSelection } from "../src/richSelection";

const steps = (a: number, b: number) => Math.abs(a - b);
const summary = (keys: { key: string; shift: boolean }[]) => keys.map((k) => (k.shift ? "S-" : "") + (k.key === "ArrowLeft" ? "L" : "R")).join(" ");

describe("keyboard selection planning", () => {
  test("dragging the end handle only moves the focus", () => {
    const { keys, next } = planSelection({ anchor: 2, focus: 10 }, 2, 12, steps);
    expect(summary(keys)).toBe("S-R S-R");
    expect(next).toEqual({ anchor: 2, focus: 12 });
  });
  test("dragging the start handle keeps the end anchored once established", () => {
    let sel = { anchor: 10, focus: 10 };
    const first = planSelection(sel, 6, 10, steps, true);
    expect(summary(first.keys)).toBe("S-L S-L S-L S-L");
    sel = first.next;
    const second = planSelection(sel, 4, 10, steps, true);
    expect(summary(second.keys)).toBe("S-L S-L");
    const back = planSelection(second.next, 7, 10, steps, true);
    expect(summary(back.keys)).toBe("S-R S-R S-R");
    expect(back.next).toEqual({ anchor: 10, focus: 7 });
  });
  test("select all from a caret", () => {
    const { keys, next } = planSelection({ anchor: 5, focus: 5 }, 0, 8, steps);
    expect(summary(keys)).toBe("L L L L L S-R S-R S-R S-R S-R S-R S-R S-R");
    expect(next).toEqual({ anchor: 0, focus: 8 });
  });
  test("a new unrelated selection collapses toward its anchor first", () => {
    const { keys } = planSelection({ anchor: 2, focus: 6 }, 8, 9, steps);
    expect(summary(keys)).toBe("R R R S-R");
  });
});
