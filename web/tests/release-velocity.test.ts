import { expect, test } from "bun:test";
import { ReleaseVelocity } from "../src/releaseVelocity";

test("a flick released while moving keeps its speed", () => {
  const v = new ReleaseVelocity();
  for (let t = 0; t <= 100; t += 16) v.add(t, 0, t * 2);
  expect(v.velocity(100).y).toBeGreaterThan(1.6);
});

test("stopping before lifting does not coast", () => {
  const v = new ReleaseVelocity();
  for (let t = 0; t <= 100; t += 16) v.add(t, 0, t * 2);
  // Finger rests (no events) briefly, then lifts: no coast at all.
  expect(v.velocity(140).y).toBe(0);
  expect(v.velocity(260).y).toBe(0);
  // Lifting straight away still flicks.
  expect(v.velocity(110).y).toBeGreaterThan(1);
});
