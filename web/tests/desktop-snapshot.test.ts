import { afterEach, beforeEach, expect, test } from "bun:test";
import { loadDesktopSnapshot, saveDesktopSnapshot } from "../src/preferences";
import type { Monitor } from "../src/api";

const previous = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
const stored = new Map<string, string>();
beforeEach(() => {
  stored.clear();
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: {
    getItem: (key: string) => stored.get(key) ?? null, setItem: (key: string, value: string) => stored.set(key, value),
  } });
});
afterEach(() => { if (previous) Object.defineProperty(globalThis, "localStorage", previous); else Reflect.deleteProperty(globalThis, "localStorage"); });

const tv: Monitor = { edid: "tv", name: "TV", manufacturer: "LG", port: "HDMI-1", control_backend: "tv", brightness: 40, tv_state: { paired: true, pairing: false, on: true, volume: 12, muted: false } };

test("remembers a TV but not whether it is on", () => {
  saveDesktopSnapshot({ monitors: [tv], layouts: [{ id: "tv", name: "TV", aliases: [], monitors: [] }], currentLayout: "tv" });
  const { monitors, layouts, currentLayout } = loadDesktopSnapshot();
  expect(monitors).toEqual([{ edid: "tv", name: "TV", manufacturer: "LG", port: "HDMI-1", control_backend: "tv" }]);
  expect(layouts.map(layout => layout.id)).toEqual(["tv"]);
  expect(currentLayout).toBe("tv");
});

test("an unpaired TV is not offered from memory", () => {
  saveDesktopSnapshot({ monitors: [{ ...tv, tv_state: { ...tv.tv_state!, paired: false } }], layouts: [], currentLayout: "" });
  expect(loadDesktopSnapshot().monitors).toEqual([]);
});

test("damaged storage opens empty", () => {
  for (const value of ["{", "null", "[]", '{"monitors":[null,{}],"layouts":[{"id":"x"}],"currentLayout":3}']) {
    stored.set("ottoman-desktop-snapshot", value);
    expect(loadDesktopSnapshot()).toEqual({ monitors: [], layouts: [], currentLayout: "" });
  }
});
