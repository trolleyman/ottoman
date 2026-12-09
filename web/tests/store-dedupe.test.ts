import { expect, test } from "bun:test";
import { client, useStore } from "../src/store";

// Polls refetch identical data every few seconds; that must not notify
// subscribers (each notification re-rendered the whole remote on the phone).
test("an unchanged poll leaves the store untouched", async () => {
  const sinks = [{ id: 1, name: "z407", description: "Logi Z407", volume: 0.5, muted: false, default: true }];
  client.default.getAudioSinks = (() => Promise.resolve(structuredClone(sinks))) as unknown as typeof client.default.getAudioSinks;
  await useStore.getState().fetchAudioSinks(true);
  const before = useStore.getState().audioSinks;
  let notifications = 0;
  const unsubscribe = useStore.subscribe(() => { notifications++; });
  await useStore.getState().fetchAudioSinks(true);
  await useStore.getState().fetchAudioSinks(true);
  unsubscribe();
  expect(useStore.getState().audioSinks).toBe(before);
  // Only the in-flight bookkeeping changes; the data and loading flags don't.
  expect(notifications).toBeLessThanOrEqual(4);
  sinks[0].volume = 0.6;
  await useStore.getState().fetchAudioSinks(true);
  expect(useStore.getState().audioSinks).not.toBe(before);
});
