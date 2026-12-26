import type { Browser } from 'playwright';

interface Desktop { value: string; anchor: number; focus: number }

/** Selecting while the desktop is still catching up: straight after typing,
 *  typing straight after selecting, and dragging a handle. The phone and the
 *  desktop must end on the same selection, and the phone must never move the
 *  selection out from under the finger. */
export async function checkSelectionRaces(browser: Browser, base: string) {
  const failures: string[] = [];
  for (const editable of [true, false]) {
    const page = await browser.newPage({ viewport: { width: 402, height: 874 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
    await page.addInitScript(() => localStorage.setItem('ottoman-trackpad-settings', JSON.stringify({
      mirrorFocusedText: true, customKeyboard: true, swipeTyping: true,
    })));
    await page.addInitScript((editable: boolean) => {
      const Native = window.WebSocket;
      class FakeSocket extends EventTarget {
        readyState = 1; onmessage: ((event: { data: string }) => void) | null = null; onclose: (() => void) | null = null;
        value = ''; anchor = 0; focus = 0; revision = 1;
        constructor() { super(); Object.assign(window, { desktop: this }); setTimeout(() => this.emit(), 0); }
        /** Snapshot now, deliver after the link delay. */
        emit(delay = 0, extra: object = {}) {
          const data = JSON.stringify({ type: 'textcontext', fieldId: 'f', revision: ++this.revision, value: this.value, selectionStart: Math.min(this.anchor, this.focus), selectionEnd: Math.max(this.anchor, this.focus), windowStart: 0, available: true, editable, multiline: true, protected: false, password: false, ...extra });
          setTimeout(() => this.onmessage?.({ data }), delay);
        }
        put(start: number, end: number, text: string) {
          const chars = Array.from(this.value);
          this.value = chars.slice(0, start).join('') + text + chars.slice(end).join('');
          this.anchor = this.focus = start + Array.from(text).length;
        }
        send(raw: string) {
          const m = JSON.parse(raw) as { type: string; text: string; key: string; modifiers?: string[]; start: number; end: number; requestId: number; selectionOnly?: boolean };
          if (m.type === 'textwatch') this.emit();
          if (m.type === 'textedit') {
            if (m.selectionOnly) { this.anchor = m.start; this.focus = m.end; } else this.put(m.start, m.end, m.text);
            this.emit(60, { requestId: m.requestId }); this.emit(60);
          }
          const low = Math.min(this.anchor, this.focus), high = Math.max(this.anchor, this.focus);
          if (m.type === 'text') { this.put(low, high, m.text); this.emit(120); }
          if (m.type !== 'keydown') return;
          if (m.key === 'Backspace') this.put(low === high ? Math.max(0, low - 1) : low, high, '');
          else if (m.key === 'ArrowLeft' || m.key === 'ArrowRight') {
            const step = m.key === 'ArrowLeft' ? -1 : 1;
            const moved = Math.max(0, Math.min(this.value.length, this.focus + step));
            if (m.modifiers?.includes('shift')) this.focus = moved;
            else this.anchor = this.focus = low === high ? moved : step < 0 ? low : high;
          } else return;
          this.emit(120);
        }
        close() { this.readyState = 3; }
      }
      window.WebSocket = new Proxy(Native, { construct: (target, args: [string]) => args[0].includes('/api/trackpad') ? new FakeSocket() : new target(...args) });
    }, editable);
    const kind = editable ? 'normal' : 'keystroke-driven';
    const field = page.getByLabel('Remote text', { exact: true });
    const read = () => page.evaluate(() => {
      const { value, anchor, focus } = (window as unknown as { desktop: Desktop }).desktop;
      const input = document.querySelector<HTMLTextAreaElement>('textarea[aria-label="Remote text"]')!;
      return { desktop: `${value}|${Math.min(anchor, focus)}-${Math.max(anchor, focus)}`, phone: `${input.value}|${input.selectionStart}-${input.selectionEnd}` };
    });
    const expectBoth = async (what: string, want: string) => {
      const got = await read();
      if (got.desktop !== want || got.phone !== want) failures.push(`${what} (${kind} field): wanted ${want}, got ${JSON.stringify(got)}`);
    };
    const type = async (text: string) => { for (const letter of text) await page.locator(`[data-letter="${letter}"]`).tap(); };
    const select = (start: number, end: number) => field.evaluate((input: HTMLTextAreaElement, [start, end]) => {
      input.focus(); input.setSelectionRange(start, end); document.dispatchEvent(new Event('selectionchange'));
    }, [start, end]);
    const settle = () => page.waitForTimeout(1500);
    try {
      await page.goto(base + '/remote');
      await page.getByRole('status', { name: 'Desktop text: connected', exact: true }).waitFor();
      await page.locator('[data-swipe-ready="true"]').waitFor();

      await type('abcdefgh');
      await select(2, 5);
      await settle();
      await expectBoth('Selecting straight after typing', 'abcdefgh|2-5');

      await select(6, 8); await settle();
      const key = (await page.locator('[data-letter="x"]').boundingBox())!;
      await select(1, 3); // then a real tap, inside the settling delay
      await page.touchscreen.tap(key.x + key.width / 2, key.y + key.height / 2);
      await settle();
      await expectBoth('Typing straight after selecting', 'axdefgh|2-2');

      await select(3, 6);
      await page.getByRole('button', { name: 'Backspace', exact: true }).tap();
      await settle();
      await expectBoth('Deleting straight after selecting', 'axdh|3-3');

      await type('ijklmnop'); await settle();
      // Drag the end handle out and back, as iOS reports it.
      const jumps = await field.evaluate(async (input: HTMLTextAreaElement) => {
        const jumps: string[] = [];
        const path = [3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 11, 10, 9, 8, 7, 6, 6, 6, 7, 8, 9];
        let last = '';
        input.focus();
        for (const end of path) {
          const now = `${input.selectionStart}-${input.selectionEnd}`;
          if (last && now !== last) jumps.push(`${last} became ${now}`);
          input.setSelectionRange(2, end); document.dispatchEvent(new Event('selectionchange'));
          last = `2-${end}`;
          await new Promise(done => setTimeout(done, 45));
        }
        for (let i = 0; i < 20; i++) {
          await new Promise(done => setTimeout(done, 20));
          const now = `${input.selectionStart}-${input.selectionEnd}`;
          if (now !== last) { jumps.push(`${last} became ${now} after letting go`); last = now; }
        }
        return jumps;
      });
      if (jumps.length) failures.push(`Dragging a handle (${kind} field) moved the selection by itself: ${jumps.join(', ')}`);
      await settle();
      await expectBoth('Dragging a handle', 'axdijklmnoph|2-9');
    } finally { await page.close(); }
  }
  if (failures.length) throw Error(failures.join('\n'));
  console.log('PASS: selections made while the desktop catches up stay put and land where they were made');
}
