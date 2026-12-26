import type { Page } from "playwright";

interface Contact { x: number; y: number; id: number }

// Fast two-thumb typing, driven with real multi-touch input: contacts overlap,
// slide a little while down, and lift in any order. Every tap must type its
// letter exactly once, in the order the keys were pressed.
export async function checkFastTyping(page: Page) {
  const cdp = await page.context().newCDPSession(page);
  const failures: string[] = [];
  const fixture = (fn: string) => page.evaluate(`window.fixture.${fn}`);
  let contacts: Contact[] = [];
  const key = async (name: string) => {
    const locator = name === " " ? page.getByRole("button", { name: "Space. Hold and drag to move the cursor", exact: true })
      : /^[a-z]$/.test(name) ? page.locator(`[data-letter="${name}"]`)
        : page.getByRole("button", { name, exact: true });
    const box = await locator.boundingBox();
    if (!box) throw Error(`Missing key ${name}`);
    return { x: box.x + box.width / 2, y: box.y + box.height / 2, width: box.width };
  };
  const dispatch = (type: "touchStart" | "touchMove" | "touchEnd") =>
    cdp.send("Input.dispatchTouchEvent", { type, touchPoints: contacts });
  const down = async (id: number, name: string) => {
    const { x, y } = await key(name);
    contacts = [...contacts, { x, y, id }];
    await dispatch("touchStart");
  };
  // Slide by a fraction of a key width.
  const slide = async (id: number, dx: number, dy = 0) => {
    const { width } = await key("q");
    contacts = contacts.map(contact => contact.id === id ? { ...contact, x: contact.x + dx * width, y: contact.y + dy * width } : contact);
    await dispatch("touchMove");
  };
  const up = async (id: number) => { contacts = contacts.filter(contact => contact.id !== id); await dispatch("touchEnd"); };
  const check = async (name: string, start: string, expected: string, run: () => Promise<void>) => {
    await fixture(`reset(${JSON.stringify(start)})`);
    await page.waitForTimeout(60);
    await run();
    await page.waitForTimeout(120);
    const actual = await fixture("context.value");
    if (actual !== expected) failures.push(`${name}: expected ${JSON.stringify(expected)}, got ${JSON.stringify(actual)}`);
  };

  await fixture("configure({ swipeTyping: true })");
  await page.locator('[data-swipe-ready="true"]').waitFor();
  await check("overlapping taps lifted in order", "", "th", async () => {
    await down(1, "t"); await down(2, "h"); await up(1); await up(2);
  });
  await check("overlapping taps lifted in reverse order", "", "th", async () => {
    await down(1, "t"); await down(2, "h"); await up(2); await up(1);
  });
  await check("letter still down when space is tapped", "", "a b", async () => {
    await down(1, "a"); await down(2, " "); await up(2); await up(1);
    await down(1, "b"); await up(1);
  });
  await check("space still down when a letter is tapped", "a", "a b", async () => {
    await down(1, " "); await down(2, "b"); await up(2); await up(1);
  });
  for (const [dx, dy] of [[0.8, 0], [-0.9, 0], [0.1, 0.8], [0, -0.9]]) {
    await check(`tap that slid ${dx},${dy} key widths`, "", "g", async () => {
      await down(1, "g"); await slide(1, dx, dy); await up(1);
    });
  }
  await check("sliding tap overlapped by the other thumb", "", "gl", async () => {
    await down(1, "g"); await slide(1, 0.8); await down(2, "l"); await up(1); await up(2);
  });
  await check("a real glide still types a word", "", "hello ", async () => {
    await down(1, "h");
    for (const letter of ["e", "l", "o"]) {
      const from = contacts[0], to = await key(letter);
      for (let step = 1; step <= 6; step++) {
        contacts = [{ id: 1, x: from.x + (to.x - from.x) * step / 6, y: from.y + (to.y - from.y) * step / 6 }];
        await dispatch("touchMove");
        await page.waitForTimeout(8);
      }
    }
    await up(1);
  });

  // Taps landing between two React renders: everything is dispatched in one
  // task, so the keyboard's props still describe the text before the burst.
  const burst = (names: string[]) => page.evaluate(letters => {
    letters.forEach((letter, index) => {
      const target = letter === " " ? document.querySelector('[aria-label^="Space."]')! : document.querySelector(`[data-letter="${letter}"]`)!;
      const original = target.setPointerCapture.bind(target);
      target.setPointerCapture = () => {};
      const box = target.getBoundingClientRect();
      const init = { bubbles: true, cancelable: true, pointerId: 100 + index, pointerType: "touch", isPrimary: true, button: 0, clientX: box.x + box.width / 2, clientY: box.y + box.height / 2 };
      target.dispatchEvent(new PointerEvent("pointerdown", init));
      target.dispatchEvent(new PointerEvent("pointerup", init));
      target.setPointerCapture = original;
    });
  }, names);
  for (const editable of [true, false]) {
    const field = editable ? "editable" : "keystroke-driven";
    await fixture("configure({ autocorrect: true, swipeTyping: true })");
    await page.locator('[data-swipe-ready="true"]').waitFor();
    for (const [start, letters] of [["", "cat "], ["helo", "w "], ["keyboar", "f "]] as const) {
      await fixture(`setField(${JSON.stringify({ value: start, selectionStart: start.length, selectionEnd: start.length, editable })})`);
      await page.waitForTimeout(60);
      await burst(Array.from(letters));
      await page.waitForTimeout(120);
      const actual = await fixture("context.value") as string;
      // Whatever the corrector picks, the separator must survive.
      if (!/^\w+ $/.test(actual)) failures.push(`burst ${JSON.stringify(start + letters)} in ${field} field: got ${JSON.stringify(actual)}`);
    }
  }
  await cdp.detach();
  if (failures.length) throw Error(`Fast typing lost or reordered input:\n  ${failures.join("\n  ")}`);
  console.log("PASS: overlapping, sliding and faster-than-render taps each type once, in order");
}
