# Phone remote: lag, hitching and text jitter - investigation notes

Findings from a debugging session on 2026-12-09/10. The setup: an iPhone
running the web remote, reaching the Pi controller over Tailscale
(`ottoman.tailc6ea62.ts.net`, direct over the LAN, via Tailscale's HTTPS
front-end on the Pi), which proxies the trackpad WebSocket to the agent on
hades (GNOME, Wayland session; GDM login screen on X11/NVIDIA). hades is wired
(`enp6s0`); the Pi and the phone are on Wi-Fi (TolleyFi; the Pi on 2.4 GHz
channel 1).

## Summary

| Symptom | Cause | Status |
|---|---|---|
| Cursor/scroll hitch "every half second" | ~100 ms delay every ~524 ms on the **phone's Wi-Fi link** to the router | **Open** - not in Ottoman; phone vs router not yet separated |
| Earlier, a compositor-side hitch | Accessible-text discovery walked ~2000 gnome-shell nodes every second | Fixed (`8e7bd18`) |
| Remote UI janky while polling | Every 3 s poll re-rendered the whole remote ~12 times | Fixed (`d2dbbab`) |
| Scroll kept going / jerked after release | Coast used stale or window-averaged speed after the thumb stopped | Fixed (`c70b932`, `85ec005`) |
| Typed letters flickering away and back | Slow-to-render writes reported as plain rejections; stale snapshots shown | Fixed (`6bbd27f`, `2892acb`) |
| Selection "going crazy" | Keystroke-driven selection rebuilt per handle event, desktop snapshots fed back | Fixed (`b40641d`) |
| "Connecting" for minutes | Unbounded dials to an asleep agent; no handshake timeout | Fixed (`b4bbb01`) |

## The half-second hitch (open)

### What was measured

Diagnostics (see [below](#diagnostics)) stamp every phone move/scroll with the
phone's clock and compare send spacing with arrival spacing at each hop.

- **Every ~524 ms, like clockwork**, messages the phone sent 16 ms apart
  arrived ~90-110 ms apart, then the rest arrived in a burst. Example run:
  `23:39:01.426, 01.957, 02.478, 03.002, 03.527` (spacing 521-531 ms).
- **The Pi sees exactly the same stalls as the desktop** (25 vs 25-26 per
  gesture, gesture by gesture), and never took over 30 ms to forward a message
  to the desktop. So the delay is before the Pi.
- **The phone isn't stalling** - its send timestamps stay ~16 ms apart through
  the gaps (a few separate phone UI stalls exist but are rarer and irregular).
- **Plain ICMP, no Ottoman involved:** pinging the phone from the *wired*
  desktop (every 20 ms) shows 80-95 ms spikes at **523-525 ms** spacing.
- **Same network, same moment, different client:** pinging the phone and the
  Pi simultaneously from the wired desktop for 5 s:
  - phone: 22 spikes over 50 ms (max 94 ms), every ~524 ms
  - Pi: one blip (77 ms), 100 ms away from any phone spike
- desktop to Pi alone: max 19 ms over 200 pings at 20 ms intervals.
- 524.288 ms is exactly **512 Wi-Fi time units** (1 TU = 1.024 ms) - the unit
  beacons and power-save schedules are expressed in. This is a Wi-Fi protocol
  timer, not an app or OS hiccup.

### Ruled out

- Ottoman's app, agent, controller and proxy (the delay appears in plain ping).
- The Pi: not throttled, 36 C, CPU idle, Wi-Fi power save off, signal -48 dBm,
  no driver errors; it isn't on the wired-desktop-to-phone ping path at all.
- Tailscale (plain LAN ping shows it).
- The GNOME extension (it only polls, asynchronously, while Quick Settings is open).
- Stale cached web app (the remote's footer showed the deployed build).
- iPhone AirDrop/Handoff (turned off: no change) and Bluetooth (turned off in
  Settings: 21 spikes in 250 pings, same spacing).
- Keeping the phone's radio awake with ~25 Hz downlink keepalives from the
  agent: no change (tried in `b40641d`, removed in `fd64fb7`).

### Not yet separated: the phone, or the router's handling of the phone

The evidence shows the problem is specific to the **phone <-> access point
link**. It does not prove whether the phone or the router is responsible. Some
access points apply per-client power-save buffering, band steering or airtime
scheduling that could produce a 512 TU rhythm for one client only.

Tests that would settle it:

1. **Another Wi-Fi client**, ideally another phone or a laptop on the same band:
   `ping -D -i 0.02 <its IP>` from hades. Spikes on it too means the router;
   none means the iPhone.
2. **The iPhone on a different access point / network** (another router, or a
   phone hotspot with hades reachable): spikes follow the phone means the phone.
3. **2.4 GHz vs 5 GHz** for the iPhone, if the router can expose them
   separately; and whether TolleyFi has mesh nodes/extenders the phone may be
   joined to instead of the main router.
4. The router's client list: band, PHY rate and any "power save" flag for the
   iPhone.

### Tried and reverted

- **Cursor prediction** (`6e1285e`, reverted `2ca9a2b`): the agent extrapolated
  the cursor while moves were overdue and reconciled when they arrived. It
  landed exactly but felt awkward in use. Adding a jitter buffer instead was
  ruled out (it adds constant latency).

## Other findings (fixed)

### Compositor hitch from accessible-text discovery

With text mirroring on and no editable field focused, the agent re-ran a
breadth-first search of the whole AT-SPI tree once a second. gnome-shell (the
compositor) exposes ~2000 accessible nodes; each walk was ~1.4 s of
synchronous D-Bus calls on its main thread. Discovery now prunes inactive
top-level windows (`internal/textcontext/native_linux.go`). Measured with a
probe timing a trivial gnome-shell D-Bus property read every 4 ms.

### Phone re-render churn

`RemotePage` subscribed to the whole store; each 3 s poll (four fetches, plus
loading/in-flight flags) re-rendered the remote, trackpad and keyboard ~12
times. The store now drops unchanged updates (keeping references), pages use
narrow selectors, `Trackpad` is memoised, and polls no longer bump the socket
refresh key.

### Scroll release

Coasting used the last move's speed, but a resting finger sends no events, so
stop-then-lift coasted at full speed. Then, averaging over the last 80 ms still
coasted at a fraction of the earlier speed after a pause (a late jerk). Now:
no coast if the finger was still for more than 32 ms before lifting, and
releases slower than 0.12 px/ms aren't flicks (`web/src/releaseVelocity.ts`).

### Text sync (editable fields)

A deterministic end-to-end simulation (`web/tests/textSyncSim.ts`, run
`bun tests/textSyncSim.ts` in `web/`) of the phone model, ordered jittery
network, the agent's session loop and a lagging app reproduced the jitter.
Over 50 seeded runs per scenario, before vs after:

| Scenario | Before | After |
|---|---|---|
| Occasionally slow app | 203 flickers, letters lost in 50/50 runs | 0, 0 |
| Selection drag, select all, type over | 7305 wrong-selection moments, 47/50 runs ending wrong | 0, 0 |

Causes: a write the app showed late (>400 ms) was reported as a plain
rejection, so the phone reset and dropped queued letters; any selection
reaching the end of the text was mistaken for a browser's inline autocomplete
and discarded; and each letter was its own round trip behind a slow app. The
agent now flags rejections as `stale` (not applied: resend) or `applied`
(written, not yet visible: wait); the phone holds its own text and ignores
snapshots it knows are history, and merges queued letters.

### Keyboard-driven selection (non-editable fields, e.g. Electron apps)

Fields like the Claude desktop message box expose text but not editable text,
so the phone drives them with keystrokes. Each handle event collapsed and
re-walked the selection with dozens of arrow presses, and each intermediate
desktop snapshot reset the phone's selection under the finger - a feedback
loop. Now the phone holds its selection until the desktop matches (or 1 s),
handle drags settle for 90 ms, and only the difference is replayed with the
other end anchored (`web/src/richSelection.ts`). Confirmed fixed on the phone.

### Login screen

The GDM greeter runs on X11 with NVIDIA connector names (`HDMI-0`) while
layouts are captured under Mutter (`HDMI-1`), so layouts failed with "not
connected" and a reused port name could hit the wrong display. xrandr now reads
EDIDs and matches by display identity; the greeter adopts the session's
arrangement for the displays already lit.

## Diagnostics

Opt-in, lengths and offsets only (never typed text):

```bash
# desktop agent
mkdir -p ~/.config/systemd/user/ottoman-agent.service.d
printf '[Service]\nEnvironment=OTTOMAN_DEBUG_INPUT=1\n' > ~/.config/systemd/user/ottoman-agent.service.d/debug-input.conf
systemctl --user daemon-reload && systemctl --user restart ottoman-agent
journalctl --user -u ottoman-agent -f | grep -E 'input-diag|text-diag'
```

Do the same on the Pi for `ottoman-controller`; its log is read with
`journalctl _SYSTEMD_USER_UNIT=ottoman-controller.service -f`. Remove the
`debug-input.conf` files and restart to turn it off.

What the lines mean:

- `input-diag[pi|desktop] ... sent Nms apart but arrived Mms apart` - the
  network delayed messages the phone sent on time.
- `... phone sent nothing for Nms` - the phone itself paused (UI thread).
- `gesture: ...` - per-gesture summary at that hop.
- `phone {"kind":"stall",...}` - a phone frame took over 50 ms.
- `phone {"kind":"view",...}` / `text-diag ...` - text box contents (length,
  selection) and each edit's outcome and timing.

Network baseline without Ottoman:

```bash
ping -D -c 250 -i 0.02 <phone IP>   # from the wired desktop
```
