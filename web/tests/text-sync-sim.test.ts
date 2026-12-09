import { describe, expect, test } from "bun:test";
import { RemoteText } from "../src/remoteText";
import { scenarios, simulate } from "./textSyncSim";

// End-to-end replay of phone typing and selection against a simulated agent
// and a lagging desktop app (see textSyncSim.ts). The phone must never show a
// stale state, and phone and desktop must end up agreeing.
describe("phone text sync under realistic timing", () => {
  for (const [name, options] of Object.entries(scenarios)) {
    test(name, () => {
      const want = options.selection ? "new" : options.text;
      for (let seed = 1; seed <= 20; seed++) {
        const r = simulate((send, onChange, now, schedule) => new RemoteText(send, onChange, now, schedule), { ...options, seed });
        expect({ seed, flickers: r.flickers, wrongText: r.wrongText, selectionJumps: r.selectionJumps }).toEqual({ seed, flickers: 0, wrongText: 0, selectionJumps: 0 });
        expect({ seed, phone: r.phoneFinal, desktop: r.desktopFinal }).toEqual({ seed, phone: want, desktop: want });
      }
    });
  }
});
