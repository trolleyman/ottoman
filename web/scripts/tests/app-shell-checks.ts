import type { Browser } from "playwright";

/** The remote behaves like an app: nothing above the trackpad, the page never
 *  scrolls, and the last known TV is listed before the desktop answers. */
export async function checkAppShell(browser: Browser, base: string) {
  const page = await browser.newPage({ viewport: { width: 402, height: 874 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
  const assert = (condition: unknown, message: string) => { if (!condition) throw Error(message); };
  try {
    await page.addInitScript(() => localStorage.setItem("ottoman-desktop-snapshot", JSON.stringify({
      monitors: [{ edid: "tv", name: "TV", manufacturer: "", port: "", control_backend: "tv", capabilities: { power: true, volume: true, brightness: true } }],
      layouts: [{ id: "tv", name: "TV only", aliases: [], monitors: [] }], currentLayout: "tv",
    })));
    let answer = () => {};
    const answered = new Promise<void>(resolve => { answer = resolve; });
    let on = false;
    await page.route("**/api/monitors", async route => {
      await answered;
      await route.fulfill({ json: [{ edid: "tv", name: "TV", manufacturer: "", port: "", control_backend: "tv", capabilities: { power: true, volume: true, brightness: true }, tv_state: { paired: true, pairing: false, on, volume: 12, muted: false } }] });
    });
    await page.goto(base + "/remote");
    const pad = page.getByLabel(/Trackpad\. Tap to click/);
    await page.locator('.remote-connection i[data-connected="true"]').waitFor();
    await pad.waitFor();
    const top = (await pad.boundingBox())!.y;
    assert(top <= 12, `Nothing may sit above the trackpad, found ${top}px`);
    await page.screenshot({ path: process.env.SHELL_SHOT ?? "/tmp/ottoman-shell.png" });

    // Drag from the keyboard gaps, a key and the trackpad; the page stays put.
    const cdp = await page.context().newCDPSession(page);
    for (const [x, y] of [[200, 200], [5, 500], [200, 700], [201, 860]]) {
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] });
      for (let step = 1; step <= 6; step++) await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x, y: y - step * 25 }] });
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    }
    const moves = await page.evaluate(() => {
      const prevented = (selector: string) => {
        const target = document.querySelector(selector)!;
        target.dispatchEvent(new Event("touchstart", { bubbles: true, cancelable: true }));
        const move = new Event("touchmove", { bubbles: true, cancelable: true });
        target.dispatchEvent(move);
        return move.defaultPrevented;
      };
      return { key: prevented('[data-letter="g"]'), shell: prevented(".pc-remote"), field: prevented("textarea"), scrollY: window.scrollY, body: getComputedStyle(document.body).position };
    });
    assert(moves.key && moves.shell && !moves.field && moves.scrollY === 0 && moves.body === "fixed", `The page must stay still: ${JSON.stringify(moves)}`);

    await page.getByRole("button", { name: "Open menu", exact: true }).tap();
    const power = page.locator(".remote-tv-power").getByRole("switch");
    await power.waitFor();
    assert(await power.isDisabled(), "A TV of unknown state must be listed with its power switch disabled");
    await page.waitForTimeout(300);
    await page.screenshot({ path: (process.env.SHELL_SHOT ?? "/tmp/ottoman-shell.png").replace(".png", "-menu.png") });
    const scrolls = await page.locator("#remote-menu").evaluate(menu => {
      (menu as HTMLElement).style.height = "300px";
      menu.dispatchEvent(new Event("touchstart", { bubbles: true, cancelable: true }));
      const move = new Event("touchmove", { bubbles: true, cancelable: true });
      menu.dispatchEvent(move);
      (menu as HTMLElement).style.height = "";
      return !move.defaultPrevented;
    });
    assert(scrolls, "The menu must still scroll");
    answer();
    await page.waitForFunction(() => !(document.querySelector('.remote-tv-power [role="switch"]') as HTMLButtonElement).disabled);
    assert(await power.getAttribute("aria-checked") === "false", "A TV known to be off must be switchable on");
    on = true;
    await page.waitForFunction(() => document.querySelector('.remote-tv-power [role="switch"]')?.getAttribute("aria-checked") === "true");

    await page.getByRole("button", { name: "Keyboard settings", exact: true }).tap();
    await page.waitForTimeout(350);
    const overlap = await page.evaluate(() => {
      const menu = document.querySelector(".remote-corner")!.getBoundingClientRect(), back = document.querySelector('[aria-label="Back to keyboard"]')!.getBoundingClientRect();
      return menu.right > back.left && menu.left < back.right && menu.bottom > back.top && menu.top < back.bottom;
    });
    await page.screenshot({ path: (process.env.SHELL_SHOT ?? "/tmp/ottoman-shell.png").replace(".png", "-settings.png") });
    assert(!overlap, "The menu button must not cover Back");
    console.log("PASS: headerless remote stays still, and lists the last known TV before the desktop answers");
  } finally { await page.close(); }
}
