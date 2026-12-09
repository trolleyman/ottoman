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
  // Finger rests (no events) for 70ms, then lifts.
  expect(Math.abs(v.velocity(170).y)).toBeLessThan(0.3);
  expect(v.velocity(260).y).toBe(0);
});
