import type { Browser } from 'playwright';
import type { TrackpadMessage, TrackpadMessageTextContext } from '../../src/api';

export async function checkDelayedTypingEcho(browser: Browser, base: string) {
  const page = await browser.newPage({ viewport: { width: 402, height: 874 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
  let state: TrackpadMessageTextContext = {
    type: 'textcontext', fieldId: 'rich-editor', revision: 1, value: '', selectionStart: 0, selectionEnd: 0,
    windowStart: 0, available: true, editable: false, multiline: true, protected: false, password: false,
  };
  let desktop = '';
  let echo: (() => void) | undefined;
  await page.addInitScript(() => localStorage.setItem('ottoman-trackpad-settings', JSON.stringify({
    mirrorFocusedText: true, customKeyboard: true, swipeTyping: true,
  })));
  await page.routeWebSocket('**/api/trackpad', socket => {
    echo = () => {
      state = { ...state, value: desktop, selectionStart: Array.from(desktop).length, selectionEnd: Array.from(desktop).length, revision: state.revision + 1 };
      socket.send(JSON.stringify(state));
    };
    socket.send(JSON.stringify(state));
    socket.onMessage(raw => {
      const message = JSON.parse(String(raw)) as TrackpadMessage;
      if (message.type === 'textwatch') socket.send(JSON.stringify(state));
      if (message.type === 'text') desktop += message.text;
      if (message.type === 'keydown' && message.key === 'Enter') desktop += '\n';
    });
  });
  try {
    await page.goto(base + '/remote');
    await page.getByRole('status', { name: 'Desktop text: connected', exact: true }).waitFor();
    await page.getByLabel(/Trackpad\. Tap to click/).focus();
    await page.locator('[data-swipe-ready="true"]').waitFor();
    const phrase = 'also\ncharacters\n\nlast line';
    let expected = '';
    for (const character of phrase) {
      const key = character === '\n' ? page.getByRole('button', { name: 'Enter', exact: true })
        : character === ' ' ? page.getByRole('button', { name: 'Space. Hold and drag to move the cursor', exact: true })
        : page.locator(`[data-letter="${character}"]`);
      const box = await key.boundingBox();
      if (!box) throw Error(`Missing key ${JSON.stringify(character)}`);
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
      await page.mouse.down();
      // The preceding letter's desktop echo arrives while the next tap is held.
      echo!();
      await page.waitForFunction(value => document.querySelector('[data-text-preview] [data-caret-text]')?.textContent === value + '\u200b', expected);
      if (expected.length % 2) await page.mouse.move(box.x + box.width / 2 + 1, box.y + box.height / 2);
      await page.mouse.up();
      expected += character;
      // Wait for WebSocket delivery without publishing this key's desktop echo.
      for (let attempt = 0; desktop !== expected && attempt < 50; attempt++) await page.waitForTimeout(10);
      if (desktop !== expected) throw Error(`Typing lost a character or newline: expected ${JSON.stringify(expected)}, received ${JSON.stringify(desktop)}`);
    }
    echo!();
    await page.waitForFunction(value => document.querySelector('[data-text-preview] [data-caret-text]')?.textContent === value + '\u200b', phrase);
    const start = await page.locator('[data-letter="h"]').boundingBox();
    const finish = await page.locator('[data-letter="e"]').boundingBox();
    if (!start || !finish) throw Error('Missing swipe keys');
    await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
    await page.mouse.down();
    await page.mouse.move(finish.x + finish.width / 2, finish.y + finish.height / 2, { steps: 5 });
    const external = desktop + '\nexternal';
    desktop = external;
    echo!();
    await page.waitForFunction(value => document.querySelector('[data-text-preview] [data-caret-text]')?.textContent === value + '\u200b', external);
    await page.mouse.up();
    await page.waitForTimeout(50);
    if (desktop !== external) throw Error('An invalidated glide became a stray tap');
    console.log('PASS: delayed desktop echoes during held taps preserve also, characters, spaces and consecutive newlines');
  } finally { await page.close(); }
}

/** A slow or bursty link: desktop messages arrive together, or behind what has
 *  been typed since. Letters must neither stall on the phone nor flick away. */
export async function checkBurstyDesktop(browser: Browser, base: string) {
  for (const editable of [true, false]) {
    const page = await browser.newPage({ viewport: { width: 402, height: 874 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
    await page.addInitScript(() => localStorage.setItem('ottoman-trackpad-settings', JSON.stringify({
      mirrorFocusedText: true, customKeyboard: true, swipeTyping: true,
    })));
    // An in-page socket, so several messages can land before React renders.
    await page.addInitScript((editable: boolean) => {
      const Native = window.WebSocket;
      class FakeSocket extends EventTarget {
        static CONNECTING = 0; static OPEN = 1; static CLOSED = 3;
        readyState = 1; onmessage: ((event: { data: string }) => void) | null = null; onclose: (() => void) | null = null;
        value = ''; revision = 1;
        constructor() { super(); Object.assign(window, { desktop: this }); setTimeout(() => this.emit(), 0); }
        emit(extra: object = {}) {
          const caret = Array.from(this.value).length;
          this.onmessage?.({ data: JSON.stringify({ type: 'textcontext', fieldId: 'f', revision: ++this.revision, value: this.value, selectionStart: caret, selectionEnd: caret, windowStart: 0, available: true, editable, multiline: true, protected: false, password: false, ...extra }) });
        }
        send(raw: string) {
          const message = JSON.parse(raw) as { type: string; text: string; start: number; end: number; requestId: number };
          if (message.type === 'textwatch') setTimeout(() => this.emit(), 0);
          if (message.type === 'textedit') {
            const chars = Array.from(this.value);
            this.value = chars.slice(0, message.start).join('') + message.text + chars.slice(message.end).join('');
            // The acknowledgment and the next poll, back to back.
            setTimeout(() => { this.emit({ requestId: message.requestId }); this.emit(); }, 60);
          }
          if (message.type === 'text') {
            const value = this.value += message.text;
            setTimeout(() => { const latest = this.value; this.value = value; this.emit(); this.value = latest; }, 150);
          }
        }
        close() { this.readyState = 3; }
      }
      window.WebSocket = new Proxy(Native, { construct: (target, args: [string]) => args[0].includes('/api/trackpad') ? new FakeSocket() : new target(...args) });
    }, editable);
    try {
      await page.goto(base + '/remote');
      await page.getByRole('status', { name: 'Desktop text: connected', exact: true }).waitFor();
      await page.locator('[data-swipe-ready="true"]').waitFor();
      await page.evaluate(() => {
        const seen: string[] = []; Object.assign(window, { seen });
        const read = () => { const text = document.querySelector('[data-text-preview] [data-caret-text]')?.textContent?.replace('\u200b', '') ?? ''; if (seen.at(-1) !== text) seen.push(text); requestAnimationFrame(read); };
        read();
      });
      const phrase = 'quickbrownfox';
      for (const letter of phrase) { await page.locator(`[data-letter="${letter}"]`).tap(); await page.waitForTimeout(40); }
      await page.waitForTimeout(700);
      const { value, seen } = await page.evaluate(() => { const w = window as unknown as { desktop: { value: string }; seen: string[] }; return { value: w.desktop.value, seen: w.seen }; });
      const field = editable ? 'editable' : 'keystroke-driven';
      if (value !== phrase) throw Error(`Fast typing never reached the ${field} desktop field: ${JSON.stringify(value)}`);
      const flick = seen.findIndex((text, index) => index > 0 && text.length < seen[index - 1].length);
      if (flick > 0) throw Error(`Typed letters flicked away in a ${field} field: ${JSON.stringify(seen.slice(flick - 1, flick + 2))}`);
    } finally { await page.close(); }
  }
  console.log('PASS: bursts of desktop messages and late echoes neither stall typing nor take letters back');
}
