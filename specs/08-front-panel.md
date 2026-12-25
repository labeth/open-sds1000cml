# 08 — Front Panel

The front panel is input-only from the CPU's point of view for rotation/press decode, plus a
CPU-driven LED latch. Physical events (button presses, knob rotation, knob presses) arrive as an
FPGA interrupt; the CPU reads the key/encoder matrix over the GPMC bus and decodes it in software.
Status LEDs are driven by writing a 16-bit shadow word to a CS3 latch, also over the GPMC bus.

Two hard facts shape everything below:

1. **The key-matrix read and the LED latch are on the GPMC bus.** The GPMC bus has exactly one
   owner — the acquisition engine goroutine — because the per-frame capture-halt is only safe if no
   other consumer touches the bus during the halt window. Therefore the panel worker never reads the
   matrix or writes the LED latch directly; it *requests* those operations and the engine performs
   them at the frame boundary (engine armed+filling, never mid-halt). See §2.
2. **The analog V/div front-end (spidev) is off the GPMC bus** and is driven directly by the panel
   worker, concurrently and safely. See §9.

This spec is self-contained enough to drive the panel and analog front-end. It has two declared
**hard prerequisites** whose numeric tables are reproduced here for convenience but owned elsewhere:
the timebase ladder (`04-timebase-and-bands.md`) and the trigger-level / offset-DAC write sequences
(`05-triggering.md`, `06-vertical-and-analog.md`). Where a value is reproduced, the owning spec is
the authority if they ever diverge.

---

## 1. Devices and file descriptors

| Purpose | Device | Access | Ownership |
|---|---|---|---|
| Key/encoder interrupt | `/dev/fpga_key` | SIGIO source only (never read for data) | **inherited fd** (reuse; do not open fresh) |
| Key-matrix + LED bus | `/dev/Gpmc` | ioctl register read/write | inherited fd, engine-owner only |
| Coarse V/div relay | `/dev/spidev1.0` | SPI write | panel worker, direct |
| Fine V/div gain DAC | `/dev/spidev1.1` | SPI write | panel worker, direct |

**Inherited-fd requirement (load-bearing).** A fresh `open("/dev/fpga_key")` returns **EFAULT**
("Bad address") in the post-boot state — that driver's `.open` is opener-context-dependent, exactly
like the `/dev/Gpmc` driver. The usable fd is the one opened at boot and passed down the process
tree. Locate it by scanning `/proc/self/fd` for the symlink target `/dev/fpga_key` and reuse it.
**Never `close()` it** — it is a shared boot fd. The driver's `.read` returns 0 with no
`copy_to_user`, so no key bytes are ever read from `fpga_key`; it exists only to deliver the
interrupt. All key/encoder *data* is read from the GPMC matrix registers.

### 1.1 `/dev/Gpmc` register transport (ioctl ABI)

Every GPMC register access — the matrix read, the LED latch, the offset/level DAC flushes — is one
`ioctl(gpmcFd, req, &buf)` where `buf` is a **6-byte struct** and `req` selects read vs write:

| Direction | Request code |
|---|---|
| Read | `0x80026700` |
| Write | `0x40026701` |

The 6-byte argument is:

```
buf[0] = chip-select plane   (1 = CS1 acquisition window, 3 = CS3 config selectors)
buf[1] = 0
buf[2] = sel & 0xff          selector, UN-shifted
buf[3] = (sel >> 8) & 0xff   (the kernel does the <<1 to form the byte address; do NOT pre-shift)
buf[4] = val & 0xff          value, little-endian
buf[5] = (val >> 8) & 0xff
```

- **`buf[0]` is load-bearing.** The kernel computes `index = buf[0] − 1` and picks the ioremap base
  from that index. `buf[0] = 0` yields `index = 0xFF` → a garbage base → the access **stalls for
  seconds** (this is the root of every "writes don't work / post-kill stall" symptom). Always set the
  plane: `1` for CS1, `3` for CS3.
- **Read vs write is the request code, not `buf[0]`.** A read reuses the same struct with `val = 0`
  and returns the register value little-endian in `buf[4..5]`.
- `WriteReg(sel,val)` / `ReadReg(sel)` are the CS1 shorthands (`buf[0]=1`); `WriteRegCS(3,sel,val)` /
  `ReadRegCS(3,sel)` target CS3. A selector means different things per plane (e.g. `0x09` is a reject
  byte on CS1 but the LED-latch low byte on CS3), so config actuators must name the plane; a CS3 write
  that lands on CS1 silently fails.

---

## 2. Single-owner bus discipline and the engine command surface

The GPMC bus is owned solely by the acquisition-engine goroutine. A stray CS1/CS3 access during a
capture-halt window black-screens the instrument (engine collapse, recoverable only by reboot).
Every panel operation that touches the GPMC bus is therefore routed through the owner and applied at
the **frame boundary** — the top of the engine FSM loop, where the engine is armed and filling, not
halted.

The owner exposes exactly this command surface. The controller drives only these; it never issues a
GPMC access from its own goroutine.

| Command | Kind | Signature | Bus / plane | Applied |
|---|---|---|---|---|
| Read matrix | request/reply | `ReadMatrix() (snapshot [5]uint16, ok bool)` | GPMC CS1 (config-plane ioctl read) | owner reads at frame boundary, returns a snapshot |
| Set LEDs | dirty shadow | `SetLEDs(word uint16)` | GPMC CS3 latch (`0x09/0x0a/0x0b`) | owner flushes the 4-write strobe at the frame boundary (§8.1) |
| Set offset DAC | dirty shadow | `SetOffsetDAC(ch int, code uint16)` | GPMC CS3 (`0x10/0x30` C1, `0x11/0x31` C2) | owner flushes DAC **then re-asserts the CS1 run word (selector `0x35`)** at the frame boundary (§8.3) |
| Set trigger level | dirty shadow | `SetTrigLevel(code uint16)` | GPMC CS3 (`0x14/0x34` lane A, `0x15/0x35` lane B) | owner flushes the **4-write level quad + a full engine re-arm** at the bus-idle **Arm boundary** (§8.4) |
| Set timebase | staged flag | `SetTdiv(tdivS float64) (class, lo, hi uint16, envelope, ets, ok bool)` | engine state (band re-plan) | owner re-plans the acquisition band at the frame boundary |
| Set NORM mode | atomic flag | `SetNorm(bool)` | engine flag (not a GPMC write) | takes effect immediately |
| Set running | atomic flag | `SetRunning(bool)` | engine flag (not a GPMC write) | takes effect immediately |

- `SetTdiv` returns the routed band: `class`/`lo`/`hi` are the FPGA divisor-class words, `envelope`
  and `ets` flag the slow-envelope / equivalent-time paths, and `ok=false` means the requested tdiv
  is not in the divisor table (the caller leaves the band unchanged). The controller only needs
  `ok` and (for logging) `envelope`/`ets`.
- `SetNorm`/`SetRunning` are **atomic engine flags**, not frame-boundary-flushed GPMC writes: they
  set a boolean the FSM reads on its next iteration. STOP (`SetRunning(false)`) keeps the FSM armed
  and alive on the bus (so it never wedges) but publishes no frames (display holds); it does not
  stop servicing panel commands.

Implementation shape:

- Reads use a request/reply channel; writes set a "dirty" shadow word under a mutex. The owner
  drains all of these in one `serviceCommands()` call at the top of each FSM iteration. This is the
  **only** site where a panel/LED/offset/level GPMC access occurs.
- `ReadMatrix()` enqueues a reply channel (non-blocking; returns `ok=false` if the queue is full)
  and waits up to **200 ms** for the owner to answer. If the owner is in a long wait, the read fails
  and the caller retries on the next interrupt / re-sync tick.
- **Panel-response latency is bounded by the frame time.** Fast/deep bands (~15–32 fps) register a
  press in 30–66 ms; slow/roll bands can take up to ~250 ms. This is the correct cost of
  single-owner safety.

**A CS1 config-plane matrix read does NOT pop the sample FIFO** and is safe during fill, which is
why it can be serviced at the frame boundary without disturbing acquisition.

**Constructor contract.** The controller does not own the timebase ladder or the boot band — the
engine/timebase module injects them: `NewController(eng, fe, tdivs []float64, startTdiv float64)`.
`tdivs` is the ordered timebase ladder (ascending, from `04-timebase-and-bands.md`); `startTdiv` is
the boot band. `fe` may be nil (no analog front-end — V/div becomes inherited/digital only).

---

## 3. Interrupt input path

The panel worker arms an interrupt on the inherited `/dev/fpga_key` fd and decodes the matrix on
each interrupt, with a periodic safety re-sync.

1. Find the inherited `/dev/fpga_key` fd (§1).
2. Register a SIGIO handler / notification channel.
3. `fcntl(fd, F_SETOWN, getpid())` — direct this fd's SIGIO to this process (per-fd, opener-agnostic).
4. `fcntl(fd, F_SETFL, flags | O_ASYNC)` — enable async signalling.
5. Seed the decoder once (read the matrix, record the baseline) so the first real interrupt produces
   no spurious press.
6. Loop, selecting over:
   - **SIGIO** → request a matrix snapshot from the owner and decode it **with knob decode enabled**.
     Rate-cap these reads to ~150 Hz (≥6 ms gap): a fast knob spin fires interrupts far faster than
     detents and each read round-trips through the engine. Coalesce excess interrupts into one
     trailing read.
   - **~40 ms re-sync ticker** → request a matrix snapshot and decode it, buttons **and
     knobs**.

**Degraded fallback (no SIGIO source).** If no inherited fd exists and a fresh open EFAULTs, SIGIO
cannot be armed. In that case the **40 ms poll loop is the only event trigger**; it decodes buttons and
knobs as every read does.

**Why the 40 ms re-sync is mandatory (SIGIO path).** SIGIO is a **non-queued** signal. A knob-spin
burst fires interrupts faster than the worker drains them, so signals coalesce/drop. The button
decode is a 1→0 edge detector, so a dropped *release* edge leaves that button's shadow stuck "down"
and the button goes dead until a later full re-read. The 40 ms full re-read self-heals a dropped
edge within one tick.

**Why every read must decode knobs.** The fabric counts each knob's quadrature and the matrix is
rebuilt from the counts, so no read lands mid-detent. A read also takes the detents it reports out of
the count: they are reported once. A tick that decoded buttons only threw away every detent it was the
first to see, in a bench capture 15 of 25. (The factory image had no counter: there a timer read
misread the phase, and only the interrupt's read decoded knobs.)

Benign residual: the very first press after boot is missed (the edge detector needs one read to seed
its baseline).

---

## 4. Key/encoder matrix — hardware mechanism

An 8×8 key matrix and 8 quadrature encoders are wired into four 16-bit **active-low** selector
registers, plus one shared magnitude counter. All are read on the GPMC CS1 config plane.

| Register (sel) | FPGA byte address | Contents |
|---|---|---|
| `0x64` | `0x202000C8` | matrix rows + encoder phase bits (group 0) |
| `0x65` | `0x202000CA` | matrix rows + encoder phase bits (group 1) |
| `0x66` | `0x202000CC` | matrix rows + encoder phase bits (group 2) |
| `0x67` | `0x202000CE` | matrix rows + encoder phase bits (group 3) |
| `0x69` | `0x202000D2` | **shared** knob step-magnitude counter (all knobs) |

- Byte address = CS1 window base `0x20200000` + `(sel << 1)`.
- **Idle = all ones (`0xFFFF`).** A held button or a low quadrature phase bit clears its bit (1→0).
- A **matrix snapshot** is the five words read in one pass, in order:
  `[0x64, 0x65, 0x66, 0x67, 0x69]`.
- **Quadrature is decoded and counted in HARDWARE.** There is no software quadrature state machine.
  The FPGA decodes phase and accumulates the sub-step count into `0x69`. A textbook 2-bit gray
  state machine is the wrong model — it cross-couples channels and rails values.
- `0x69` is a per-detent count (1 per detent when read once per interrupt), **not** read-to-clear and
  **not** a decaying pulse. Reading it once per SIGIO yields a stable count; dense polling produces a
  spurious "pulse/decay" artifact.

Within each selector word:

- Bit positions **6/7** and **14/15** are the two encoder quadrature phase pairs
  (`knobPhaseMask = 0xC0C0`). These bits are **never** dispatched as button edges.
- All other bit positions are matrix key bits, dispatched as buttons on a 1→0 edge.

---

## 5. Decode algorithm

Given a fresh snapshot and the previous snapshot:

### 5.1 Buttons (always decoded, both SIGIO and re-sync)

For each selector `0x64..0x67`, compute `pressed = prev &^ current` (newly cleared bits = new
presses). For each set bit in `pressed` **not** in `0xC0C0`, dispatch a button `(sel, bit)`. Then
store `current` as the new `prev`.

### 5.2 Knobs (decoded on every read)

1. **Gate:** if `0x69 == 0`, this is a plain button interrupt — do nothing (no knob moved).
2. **Which knob:** walk the encoders in the **fixed FPGA priority order** below and take the FIRST one
   whose selector has a low phase bit. Exactly **one knob is serviced per interrupt** — this is the
   cross-coupling fix; do not accumulate per-selector deltas.
3. **Direction:** in that knob's selector word, `bitLo` low → **CW (+1)**; `bitHi` low → **CCW (−1)**.
   The encoder rests in the phase bit it last stepped to, so sustained one-way rotation holds that
   bit low every detent. Do NOT gate on phase *change* — that misses continued rotation.
4. **Magnitude:** the detents turned since the last read, on every knob (see §5.3).
5. Dispatch `(knobID, dir, steps)`. Stop — one knob per event.

Fixed priority order (highest first), with phase bits `(bitLo, bitHi)`:

| Priority | Knob | Selector | bitLo (CW) | bitHi (CCW) | Step type |
|---|---|---|---|---|---|
| 1 | HORIZ POSITION | `0x67` | 14 | 15 | continuous         |
| 2 | CH2 POSITION | `0x67` | 6 | 7 | continuous         |
| 3 | TIME/DIV | `0x66` | 14 | 15 | **stepped (1/detent)** |
| 4 | CH2 V/DIV | `0x66` | 6 | 7 | **stepped (1/detent)** |
| 5 | CH1 V/DIV | `0x65` | 14 | 15 | **stepped (1/detent)** |
| 6 | ADJUST | `0x65` | 6 | 7 | continuous         |
| 7 | TRIG LEVEL | `0x64` | 14 | 15 | continuous         |
| 8 | CH1 POSITION | `0x64` | 6 | 7 | continuous         |

CW polarity reference: CH1 V/DIV rotated CW reads `0x65 = 0xBFFF` (bit14/bitLo low); CCW reads
`0x65 = 0x7FFF` (bit15/bitHi low).

### 5.3 Magnitude: every detent once

The firmware's own images count each knob's quadrature in the fabric (ADR-PANEL-SERIAL-SCAN), so the
count since the last read is exact and the magnitude is the number of steps itself, on every knob:
a read that comes late (a busy processor reads 60 to 120 ms apart) carries several detents, and three
detents of TIME/DIV are three ladder steps. The magnitude is not a speed: mapping 10 or more to 50 or
100 steps, as the factory's accel curve did, turned a late read into a jump.

- TIME/DIV and V/DIV click: four counts a click, both phases high at rest (measured: ten clicks count
  40 on each). A count the scan missed is made good at the next rest.
- POSITION, TRIG LEVEL, ADJUST and HORIZ POSITION turn smoothly and rest in any phase: four counts are
  a step. Turned back, a knob starts a new step where it turned (after two counts, so a contact on an
  edge moves nothing).
- A read that jumps further than a hand turns in the time since the last one is dropped as garbage.

---

## 6. Selector:bit map

Active-low; a press is a 1→0 edge on the listed bit of the listed selector. Codes are `sel<<8 | bit`.

### 6.1 Buttons

| Control | Selector | Bit |
|---|---|---|
| RUN/STOP | `0x65` | 2 |
| SINGLE | `0x65` | 10 |
| AUTO (Auto-Set) | `0x67` | 10 |
| CH1 | `0x66` | 4 |
| CH2 | `0x67` | 4 |
| PRINT / Hardcopy | `0x67` | 13 |

### 6.2 Softkeys (top → bottom, F1..F5)

| Softkey | Selector | Bit |
|---|---|---|
| F1 | `0x65` | 5 |
| F2 | `0x65` | 13 |
| F3 | `0x66` | 5 |
| F4 | `0x66` | 13 |
| F5 | `0x67` | 5 |

### 6.3 Knob rotation + push

Every knob has a push switch in addition to rotation.

| Knob | Rotate selector : bits (lo·hi) | Push selector : bit |
|---|---|---|
| CH1 V/DIV | `0x65` : 14·15 | `0x65` : 9 |
| CH1 POSITION | `0x64` : 6·7 | `0x64` : 1 |
| CH2 V/DIV | `0x66` : 6·7 | `0x66` : 1 |
| CH2 POSITION | `0x67` : 6·7 | `0x67` : 1 |
| TIME/DIV | `0x66` : 14·15 | `0x66` : 9 |
| HORIZ POSITION | `0x67` : 14·15 | `0x67` : 9 |
| TRIG LEVEL | `0x64` : 14·15 | `0x64` : 9 |
| ADJUST | `0x65` : 6·7 | `0x65` : 1 |

### 6.4 Menu / mode buttons

Active-low `(sel,bit)`; press is a 1→0 edge. Each printed menu key opens its tab of the settings
sheet (§7.2) and, pressed again on that tab, closes it. Two kinds of key differ. The CH1 and CH2 keys
switch their channel on or off (a notice says which) and leave any sheet as it is; the channel's tab is
its V/DIV push (§7.3). The DISPLAY key switches the focus view on and off (§7.1) while a Y-T plot shows
and no sheet is open, and is the VIEW tab's key everywhere else. The lamp column is the CS3-latch bit
(§8.2, the map is spec 02 §7.5) the key's lamp is driven on; "none" marks a key without a lamp.

| Control | Selector | Bit | Opens | Lamp |
|---|---|---|---|---|
| TRIGGER MENU | `0x64` | 10 | TRIG tab | none |
| ACQUIRE | `0x64` | 11 | ACQ tab | `0x0200` — acquisition not Normal, or super-res on |
| CURSORS | `0x64` | 12 | CURS tab | `0x0002` — the cursors are on |
| MENU (on/off) | `0x64` | 13 | the workspace's sheet (§7.2) | none |
| DISPLAY | `0x65` | 3 | the focus view, else the VIEW tab | `0x0400` — a view other than Y-T, or persistence |
| MEASURE | `0x65` | 4 | MEAS tab | `0x0100` — readouts on, one or more chosen |
| SAVE/RECALL | `0x65` | 11 | FILE tab | `0x0800` — the settings are those last saved or recalled |
| HORIZONTAL MENU | `0x65` | 12 | TIME tab | none |
| UTILITY | `0x66` | 3 | BUS tab | `0x1000` — a bus is decoded |
| MATH | `0x66` | 12 | MATH/REF tab, Math row | `0x0020` — a math trace is on |
| REF | `0x67` | 12 | MATH/REF tab, Store Ref A row | `0x0080` — REF A or REF B is shown |
| HELP | `0x67` | 11 | SYS tab, the guide to the workspace | none |
| CH1 | `0x66` | 4 | none: CH1 on / off | `0x0010` — CH1 shown |
| CH2 | `0x67` | 4 | none: CH2 on / off | `0x0040` — CH2 shown |

### 6.5 Remaining control buttons

| Control | Selector | Bit | Action |
|---|---|---|---|
| SET TO 50% | `0x66` | 2 | trigger level at the midpoint of the source channel's frame; without a signal there a notice says so and the level stays |
| DEFAULT SETUP | `0x66` | 10 | factory settings, the mask and the serial trigger's match bytes cleared; any menu closes and SCOPE shows; pressed again within 10 s it puts the settings back (§7.1) |
| FORCE | `0x67` | 2 | one untriggered capture (`ForceTrigger`) |
| PRINT | `0x67` | 13 | the screen as `SDSnnnn.png` on the U-disk, named in a notice |

- **Scan procedure (for any future board revision):** with the decoder running and logging every raw
  `(sel,bit)` 1→0 edge, press one physical button in isolation and record the reported `(sel,bit)`;
  repeat per control. For an LED, drive one bit at a time (write a single-bit word through `SetLEDs`)
  and observe which lamp lights.

---

## 7. Control wiring (event → instrument action)

The panel is driven by **task workspaces** (ADR-TASK-WORKSPACES): five screens for the jobs the
instrument is used for, each laying out the LCD (spec 07 §10.3) and giving Adjust and its push a job
named on the screen, over one declarative settings model whose rows the sheets, the knobs, the F-keys
and the remote all change through the same setter. Every key is wired; none is claim-and-ignore.

A key or knob has one core name (`uimodel/panel/keys.go`), used by the panel and by the injection
API (§7.4). Keys: `run`, `single`, `auto`, `defaultsetup`, `set50`, `force`, `print`, `help`, `menu`,
`ch1`, `ch2`, `math`, `ref`, `trigmenu`, `acquire`, `display`, `horizmenu`, `measure`, `cursors`,
`utility`, `saverecall`, `f1`–`f5`, and the pushes `ch1vdivpush`, `ch2vdivpush`, `ch1pospush`,
`ch2pospush`, `triglvlpush`, `tdivpush`, `horizpospush`, `adjustpush`. Knobs: `tdiv`, `ch1vdiv`,
`ch2vdiv`, `ch1pos`, `ch2pos`, `triglevel`, `adjust`, `horizpos`.

### 7.1 Workspaces (no menu open)

F1..F5 select the workspaces on the rail beside the keys. The active workspace's key pressed again
shows its other view, opens the list of its views, or in COMPARE opens the master review. A held key
counts as one press. Entering a workspace names it and what its key does again beside the key for 1.6 s.

| Key | Workspace | Shows | Key again |
|---|---|---|---|
| F1 | SCOPE | the full trace, readings in the plot | Y-T ↔ X-Y |
| F2 | BUS | the decoded packets in fixed columns (hex and text), the bus's facts, the trace with the decode strip | the view list: Packets, Eye diagram, Stream, Visual |
| F3 | SPECTRUM | the FFT large, a small time trace, a peak table, marker, THD | the view list: FFT, Waterfall, Bode, Sound |
| F4 | MEASURE | statistics (now, mean, min, max, σ, N) of the chosen readouts, cursors | statistics ↔ all values |
| F5 | COMPARE | Master, REF A, REF B, Mask, Math rows, live difference | the master review; while a master is averaging: cancel it |

**View list.** The list stands in the F-key column with the view shown marked. F1..F4 show the view
they name, F5 runs the shown view's own action, and either closes the list. Menu, or 10 s without a
press, closes it and leaves the view as it was. F5's action is, on the packets: Adjust selects each
packet / only the packets holding the match; on the eye: clear it and fold again; on FFT and Waterfall:
the delta reference at the marker, on / off; on Sound: the tuner to the other channel. The other views
have none.

**Focus view.** The DISPLAY key gives the Y-T plot the whole screen (spec 07 §10.3) and again brings the
frame back. It changes no acquisition setting. An F1..F5 key ends it too; the key of the workspace it
hides does nothing more than that.

**Reviews.** Two writes from the panel open a review that names what they replace: a master (REF A and the
mask), and a save into a setup slot that is occupied or whose contents are not known. F1 or MENU cancels and
writes nothing. F5 writes, but only once the key that opened the review has been released; a held key and
its auto-repeat do nothing. In the master review F3 clears a mask that is set. Another F-key says that F1
cancels and F5 confirms; a key that opens a menu, and AUTO, cancel the review and do their own job. The web
page and the phone remote open a review of their own; the scope runs their call at once. Storing over an
occupied reference opens no review: it writes at once, and the same key pressed again within 10 s puts the
old reference back.

BUS's Stream view streams the bus in hardware (ADR-PANEL-DECODED-STREAM, REQ-SDS-228): entering it starts
the stream on the bus as the decoder settings name it (no detection) with the BUS sheet's stop (on a decode
error, on the Stream value, by hand), and the plot shows the live transcript; the pane says what the stream
does (starting, streaming, stopped on the trigger, stopped, not streaming and why), its units, rate, errors
and losses, and what stops it. Leaving the view (another view, another workspace, the Stream row Off) ends
the stream; its record goes to the display as a stopped stream's does, and the scope runs again, so the
packets list live. With no bus decoded the view says so and the Adjust push detects one; the stream then
starts on it. Its tools: Adjust picks the stop (a stream under way starts again with it), its push turns it
to scrolling the transcript (a running transcript holds where it is scrolled to; the push back follows the
newest lines again); RUN/STOP stops and restarts the stream; Zoom shows a stopped stream's transcript list
or its record's waveform with the lines around the trigger. Changing the protocol streams the new bus; a
detection or AUTO ends the stream while it sweeps and the view streams the bus it leaves. The BUS sheet's
Stream row is the view's: On (on the LCD, the phone or the web page) puts BUS on its Stream view, Off back
on the packets. The web page's BUS view follows the scope's: the scope entering its Stream view shows the
page's Stream view, leaving it the packets; the page's own Stream view puts the scope on its Stream view.

Auto: the BUS sheet's Protocol = Auto is no decoding mode but a detection. It finds the bus on CH1/CH2 once
and fills the protocol, channel roles, baud or bit rate, SPI mode and bit order into the decoder settings,
as if typed in; the Protocol row then reads the protocol found, and the strip, the BUS list, Stream, the
serial trigger, the web page and the phone all decode with those settings. Auto again detects again;
settings typed in are used as they are. When the settings Auto filled in decode nothing for about 2 s of
captures (at least three, a capture's units nearly all errors counting as nothing) after decoding the bus,
Auto detects once more by itself; one bad capture does not, nor does a capture the live envelope cannot
resolve or one with no edges on either line (a probe off, a pause in the traffic), nor one at another
timebase than the bus last decoded at (turned closer, a screen holds a few bits of one character), nor a
scope that captures nothing. A measured bit rate within 3 % of a Bit rate row step fills in as that step (a
500 kbit/s CAN bus measured at 509 kb/s). With no bus found the settings in use stay. Stream starts at once
from the settings (the threshold, an SPI clock rate and SENT's tick read off their decode of the frame on
screen, else of a decimated record; ARINC 429's slicer levels the engine learns from a sampled record once
the settings name it, which Stream waits up to 5 s for); the serial trigger arms on them as they stand. A
detection waits out an FPGA image load: no capture comes during one, and the frame on screen from before it
is no sample of the bus now.

AUTO in BUS frames the bus for reading instead of the autoset: it forgets the bus decoded, fits the vertical
as the autoset does (the threshold midway), runs Auto and puts the hardware trigger on the start of the
bus's frames, the trigger a tenth of the screen from the left and the timebase on whole messages with every
bit resolved. The frame start is the FPGA's: I2C's own matcher with no bytes (the address byte after every
START); the sequence trigger on SOF then any unit for SPI (the first word after its idle), Manchester, SENT,
CAN, USB and FlexRay; any word for ARINC 429 (each is a frame); a MIL-1553 command word (CMD); for UART,
whose matcher fires on every character, the pulse qualifier on a high time longer than any inside a message
(midway to the idle between messages), firing on the first start bit after it, or the edge trigger when the
messages have no idle. AUTO starts from a clean setup: a match stored before (a recalled setup's bytes)
goes, and a cancelled AUTO puts it back; entering BUS keeps a match the user set (the serial trigger arms on
it). The notice says what was chosen ("TRIG: I2C START (address byte)", "TRIG: UART first byte (idle >
200us)"). Software places the trigger point on the frame the FPGA fired in: at its SYNC, SOF or START, back
over the frame's units (the line image fires a few units into a Manchester or USB frame); an ARINC 429 or
MIL-1553 word at its label or sync. Until a placement has been learned the record keeps before the trigger
what the match covers: a frame start's four units (a SENT frame's SYNC and first nibble), else the matched
units, which end at the trigger (an ARINC 429 word of 320 us). The BUS header counts the packets the match
holds ("TRIG ON SOF ??: 2 packets"; SOF is a packet's start, CMD a MIL-1553 message's command word) and the
trigger read-out writes the match as typed ("T SER SOF ??"). SPI, UART and I2C past the general image's
receivers on 125 MHz line levels load the fast image, whose receivers work on the samples
(ADR-SAMPLE-DOMAIN-SPI): SPI past a clock of about 20 MHz (to 125 MHz), a UART past 5 MBd 8N1 (the general
receiver never re-times, so a whole-tick bit and a transmitter's 2 % must keep the stop bit's sample inside
it) or in any other format (5 to 9 data bits, parity; to 62.5 MBd), I2C whose SCL is measured past 1.5 MHz
(high-speed mode). The BUS sheet's Receiver row = Samples takes them there at any rate. The SPI clock is
measured from a capture that resolves it (a full-rate timebase, 1 us/div or faster for 50 MHz and up) and
kept at slower ones, or set on the BUS sheet's Clock rate row; one that has not triggered for 2 s is
measured again from one untriggered capture, so a bus that slowed is learned anew. The BUS sheet's Data
delay row sets where SPI's data line is read after the clock's sampling edge (-8 to 9 ns; the receiver's
register holds 8 ns with the channels' phase): a device's data settles late (a flash read at 104 MHz, 6 to 8
ns after the edge that launches it). Auto reads it at the middle of the data's eye on the last full-rate
record (an SPI bus that Auto or AUTO in BUS finds starts with Auto; a delay set by hand on the bus in use
stays): every data transition between sampling edges gives its phase, the eye is the widest phase interval
holding none; whether the middle lies after the edge (data settling late) or before it (data a little early)
is told from the bursts' ends, where a device that settles late launches once more after the last sampling
edge. The row reads the delay and the margin left each side of it ("Auto -1.8 ns, margin +3.7 ns"); the
software decoders read the data at the same delay. Every trigger fires at every timebase
(ADR-TRIGGER-ANY-TIMEBASE): the packet, frame, line and fast images (CAN, FlexRay, ARINC 429; MIL-1553,
SENT, USB; Manchester; fast SPI, UART and I2C) decimate by box averages (the fast image by picking every
2^n-th sample) while their receivers read the full-rate samples, and the qualify image's pulse width, slope
and video qualifier fires on decimated records as on full-rate ones (Average, ERES and Precision on them run
on decimated captures). An image that records raw samples only would hold the timebase at 200us/div
("200us/div at most on this trigger: its image records raw samples only, 2.1ms"); none ships. AUTO in the
other workspaces is the autoset framed for the workspace's job (REQ-SDS-224). Either sweep first puts the
trigger back to an edge and waits for the general image: measured on the qualifier or a protocol image, or
while the image went back, the vertical fit went wrong. AUTO in BUS holds a loaded qualifier image instead
(an edge triggers and captures there as on the general image, decimation too): a UART framed before keeps it
through the fit and the detection and is framed on it again, about 5 s with no image load where the load to
the general image and back took 12 s. A bus framed on the packet, frame or line image loads the general
image for the fit and its own again (11 to 15 s on SENT, CAN and ARINC 429). A stream that needs another
image (a UART's stream the general image's receiver, after AUTO left the qualifier image) starts with the
note "loading the general FPGA image, about 1 s: the qualifier image has no UART receiver" on the LCD's
stream line and the web page's.

The autoset finds the signal on a fast-to-slow timebase sweep at 2 V/div at the probe tip (the detent
nearest 2 V over the probe factor: with 10x probes at the BNC it read a 3.3 V logic swing as four codes and
found no signal), and finding nothing sweeps again at 200 mV/div at the tip (a 10x probe whose factor reads
1x, as Default setup leaves it), widens each channel's swing with
one capture of a 10 ms window (levels that change slower than the frequency found: an ARINC 429 line's data
level beside its NULL toggle), fits the vertical over about 30 cycles, reads the swing again at the V/div it
fitted (the smaller of two captures; a finer detent when it fits with 3 % to spare and the capture holds nine
tenths of the swing seen, or of its step from base to top), centres on the midpoint and puts a hardware edge
trigger at the 50 % level. A channel that showed no frequency and no more swing than noise (four codes at
2 V/div) is a quiet line or a pulse slower than every capture: it keeps 2 V/div at 0 V, where either level
of a logic line shows. The swing is read again on the screen AUTO leaves, which is not filtered as the fit's
slower one may be. Its captures there are filtered decimated ones, which
ring on a square's edges (a 3.3 V square read 3.8 V): on a two-level signal the fit allows 2 % of the step
past each level, as the screen's trace shows it. Each measurement waits for the second frame published after
a change (a frame captured before it read a wrong midpoint). Then each workspace frames it:

| Workspace | Timebase | Vertical | Also |
|---|---|---|---|
| SCOPE | the ladder step nearest two cycles | the swing on at most 7.2 of the 8 divisions (about six: 3.3 V logic at 500 mV/div) | rising edge, trigger at mid-screen |
| MEASURE | the fastest step holding at least ten cycles | the swing on at most 7.5 divisions: the finest volts per code that stays on the screen | as SCOPE; the cursors set up for a measurement by hand: the time cursors one period apart from the trigger's rising edge, the voltage cursors on the trigger source's top and base (a cursor with no period or level to take, or on a zoomed screen, stays) |
| SPECTRUM (FFT, waterfall) | the fastest step holding at least 50 cycles of the FFT source, at most 2 ms/div (the envelope bands from 5 ms/div hold no spectrum) | as MEASURE | timed and triggered on the FFT source, the marker on its fundamental; the span is what the sample rate there allows |
| COMPARE | the setup the mask built on the scope was installed at, else REF A's, else REF B's (timebase, trigger position, each channel's V/div and offset, trigger source, slope, level and hardware type) | | without a mask or reference, as SCOPE |
| BUS | the bus's own framing (above) | the swing on at most 6 divisions, the threshold midway | |

Clipping (REQ-SDS-225): after the fit, and again on three captures of the screen AUTO leaves, a channel
whose capture runs past the screen's top or bottom for four samples or more steps to the next coarser V/div
and is centred again on the widest swing seen (the capture that clipped counts, its rail a bound): at most
twice on the final screen, or on until it is off the ADC's rail and spans no more than the screen. On the
final screen a clipped trace whose own span fits is centred on its codes first (it ran off centre, not too
large). A capture at the fit's timebase can miss part of the swing (a bus's rare level, a burst), and the
swing counts every capture of the sweep. A filtered decimated capture rings past a square's levels on every
edge, so there a two-level signal clips when a level itself lies past the screen (or a stretch is at the
ADC's rail).

The notice says what AUTO did: "AUTO: 2 cycles, C1 500mV/div, C2 1V/div", "AUTO (MEASURE): 10 cycles, ...",
"AUTO (SPECTRUM): 50 cycles, span 83.3MHz, marker 1MHz", "AUTO (COMPARE): REF A's setup, 1us/div, ...", with
"coarser: it clipped" when the check stepped. The web page and the phone remote show the scope's notice when
the sweep they started ends. AUTO pressed on the web page frames for the workspace the page shows, whichever
the LCD shows (the page on BUS with the LCD on SCOPE gets BUS's AUTO; the LCD stays on SCOPE); the AUTO key
and the phone's Auto tile frame for the LCD's workspace (REQ-SDS-226). The web eye's Optimize fits with
SCOPE's AUTO from BUS too: it needs an edge trigger on the signal, not BUS's frame-start trigger.

Entry behaviour: entering a workspace changes no acquisition setting (BUS left on its Stream view starts
its stream again). BUS runs no detection, whether a
bus is decoded or not: with none decoded it offers Auto-detect (the Adjust push, the BUS sheet's
Protocol = Auto) and says that it can change the timebase, beside the manual route through the sheet.
MEASURE with nothing chosen picks Vpp and frequency of the shown channels. Each workspace remembers its
view, and SPECTRUM keeps a zoom of its own.

The search reads a decimated record first (a few thousand filtered samples a screen, tens of milliseconds)
and keeps a bus whose shortest feature spans 8 of its samples (6 for CAN and FlexRay, whose CRCs a misread
record does not pass; a UART only at a rate UARTs use); else a full-rate record of the timebase on screen,
unless the decimated record was the full-rate one already, resolves every edge it holds, or the timebase is
slower than the short record below (a megasample at 200 us/div takes seconds). Each lease ends with its
phase. A reading of one byte, a UART with a fifth of its bytes misframed or an I2C clock faster than 5 MHz
is no bus. With no bus, or only a UART of under 4 bytes or at a rate no UART uses (as likely part of another
bus's frame), the search looks again at the slowest timebase sampled at the full rate: its decimated record,
then a full-rate record a quarter as long (a fast bus's short frames, in under a second), then its whole
record. The timebase the bus is found at stays (found on the short record, BUS steps to the slowest timebase
up to the full-rate one whose live view reads it); with nothing found the timebase goes back and the scant
UART, if any, is named. A web page decodes with the scope's decoder settings and sets them (its controls are
the BUS sheet's rows); its Auto-detect runs the scope's Auto, and opening its BUS page runs none. On a
capture the FPGA's UART matcher triggered, the decode frames the characters back to back with the matched
one from where the matcher received it: a record opening inside back-to-back traffic holds no idle to frame
by.

A master (Start in the master review) averages N captures of the trigger source (the engine's Average, N =
64 by default; under a serial trigger aligned on the match's own edge, as the live captures are), stores the
result as REF A, restores the acquisition, builds the mask from the live raw captures after it as the MASK
row does (the average is the reference, not the mask: averaging captures that jitter by a fraction of a
sample flattens a probe's ringing that every raw capture shows), and turns the test on with zeroed counters;
it is refused, saying how to fix the trigger, while the trigger source does not repeat from capture to
capture.

COMPARE's Mask row push builds a mask from the live captures where there is none; once there is one it
steps the test: off, counting, stop on the first fail. The push never removes the mask: the sheet's Clear
mask row, the master review's F3 and a web page's Clear mask do. Clearing turns the test off, zeroes
its counts and captured failures, and stops a mask build or master under way.

AUTO closes any menu and keeps the workspace. DEFAULT SETUP closes any menu and the focus view and shows
SCOPE; pressed again within 10 s it puts back the settings it changed (Recall, and storing or clearing a
reference, can be undone alike). It clears the mask and the serial trigger's match bytes (no bytes, any I2C
address and direction), puts the mask build's frames and tolerance, super-res's channel, grid, stop and
target, the averaging count (16), ERES length (1), precision rate (31.25 MSa/s), roll mode (chunked), the
FFT source (C1), the master depth (64) and the stream's stop (on an error) back, chooses no measurement
(MEASURE then measures Vpp and Freq), and turns the frequency response off on C1 / C2 with its points
forgotten. The screen saver, screen off, remote notices, colours and typeface are the instrument's
preferences and stay; the SYS tab's Factory reset puts the colours and typeface back too. The VIEW tab
chooses the frequency response's reference and DUT channels (picking the other's channel swaps them) and
clears its points.

### 7.2 Settings sheets (a menu open)

MENU opens the workspace's sheet where it was left (the first time on its own first tab); the printed
keys (§6.4) open their tabs. A sheet fills the frame between its head and foot; the workspace's own
tabs come first. While a sheet, a review, the view list or the BUS byte picker is open, F1..F5 pick the
choices written beside them in the F-key column (spec 07 §10.4); actions run only from their labelled
F-key.

| Control | In a sheet |
|---|---|
| TIME/DIV | the previous / next tab (wrapping); leaves an edit or a sub-mode |
| ADJUST | the row (wrapping, over the rows not shown); in an edit: the value, or the selected digit; in the match editor: the key |
| ADJUST push | edit the row (again: done; digit by digit: the next digit); on Match bytes: the match editor; in the editor: type the key; in the byte picker: trigger on the picked bytes |
| HORIZ POSITION | the row's value: the next option, or a knob step; in a digit edit: the digit; in the editor: the cursor |
| HORIZ POSITION push | the trigger to the centre, as everywhere |
| F1..F5 | the row's choices; a number row: Down, Up and presets; an action row: its actions |
| MENU / the tab's key | close the sheet (a sub-mode: discard it) |

**Editing.** F1 cancels and brings back the value the row had, F4 sets its factory value, F5 ends the
edit. A number whose values are no ladder is edited digit by digit: Adjust turns the selected digit,
carrying as a counter does; the push goes on to the next finer digit and round to the largest; F2, F3
and Position move along the digits. So any value in the range is set exactly.

A row that the other settings leave without use is changed by no key; a press on it says what it needs.

The BUS tab's Match bytes row opens the **match editor** (a keyboard of Hex, Text and Special keys, 32
units at most): F1 cancels, F2 changes the key set, F3 types the highlighted key, as the ADJUST push
does, F4 deletes, F5 sets the match and arms the serial trigger on it. With no bus decoded that the
trigger can arm on, the match is kept and the notice says that it is not armed.

The **byte picker** opens from BUS Packets' ADJUST push or from the Match bytes row's From screen, on the
bytes decoded on the screen, the first complete message's first byte picked. ADJUST and HORIZ POSITION
move the first byte; F2 and F3 pick one fewer or one more; F5 or the ADJUST push triggers on the picked
bytes: it sets the match, arms the hardware serial trigger (type Serial) and closes the picker with a
notice of the match. F1, MENU and any key that leaves the picker (a workspace, a sheet key, AUTO) back
out with the notice `Pick cancelled: the trigger is as it was`, the match unchanged. On MIL-1553 the
picker steps and counts whole words (two bytes each), on ARINC 429 it offers the one word (three bytes) a
match can be: each ARINC word is a frame of its own, and a longer ARINC match is refused with that
reason, the matcher not armed.

### 7.3 Knobs and pushes

V/DIV, vertical POSITION, TRIG LEVEL and TIME/DIV keep their printed jobs in every workspace, and the
pushes theirs. ADJUST and its push are each workspace's tool. HORIZ POSITION moves the trigger position
(zoomed: the zoom window) and its push always puts the trigger back to the centre. The foot of the LCD
names the knobs' jobs at the moment; the phone remote reads them from `/api/status`.

| Control | Source | Action |
|---|---|---|
| TIME/DIV knob | `0x66`:14/15 | step the injected tdiv ladder → `SetTdiv`; zoomed (Y-T and FFT): the zoom factor; a sheet: its tab |
| TIME/DIV push (Zoom) | `0x66`:9 | zoom on (the last factor, 10× the first time) / off; BUS Packets: zoom onto the selected packet; FFT: zoom onto the marker; a stopped stream: its transcript / its record. A view without a zoom says so |
| CH1 / CH2 V/DIV knob | `0x65`:14/15, `0x66`:6/7 | step `vIdx` → analog front-end `SetVdiv` (§9), off-bus |
| CH1 / CH2 V/DIV push | `0x65`:9, `0x66`:1 | the channel's tab of the settings sheet (coupling, probe, offset, on / off); again closes it. The front end has no fine V/div (its 12 calibrated steps) |
| CH1 / CH2 POSITION knob | `0x64`:6/7, `0x67`:6/7 | step the offset → `SetOffsetDAC(ch, code)` (owner-flushed **with run-word re-assert**, §8.3) |
| CH1 / CH2 POSITION push (Zero) | `0x64`:1, `0x67`:1 | offset back to 0 V |
| TRIG LEVEL knob | `0x64`:14/15 | the level to the next round multiple of a 1-2-5 step of at most a twentieth of the source's V/div → `SetTrigLevel(code)` (the **4-write quad + re-arm** at the Arm boundary, §8.4) |
| TRIG LEVEL push | `0x64`:9 | the level to 50 % of the source's signal, as the SET TO 50% key |
| HORIZ POSITION knob | `0x67`:14/15 | the trigger position, 1 % of the screen a step; zoomed: the window, 2 % of the record a step; Sound: the cycles drawn, or along a take |
| HORIZ POSITION push | `0x67`:9 | the trigger to the centre, with a zoom window, the packet list's selection and a Sound take back on the trigger |
| RUN/STOP | `0x65`:2 | toggle running → `SetRunning` (a decoded stream: stop / restart it; a web page's decoded capture: end it first) |
| SINGLE | `0x65`:10 | Normal, one triggered capture, then stop (a web page's decoded capture ends first) |
| AUTO | `0x67`:10 | autoset framed for the workspace (SCOPE two cycles, MEASURE ten, SPECTRUM 50 of the FFT source, COMPARE the mask's or reference's setup); in BUS a bus scan framed for reading (a second press cancels the sweep and puts back what it changed - timebase, V/div, offsets, trigger, run mode, BUS's decoder - with the notice "AUTO cancelled: the settings are as before"; a web page's decoded capture ends first) |

Workspace tools (no menu open):

| Workspace, view | ADJUST | ADJUST push |
|---|---|---|
| SCOPE, cursors on | the cursor chosen | the other cursor |
| SCOPE, cursors off | nothing, until its push has taken a value | take the number set last in a sheet (within the last minute); again, or 10 s without use: let it go |
| BUS Packets | select a packet, or only those holding the match (zoomed: the window follows) | the byte picker; with no bus decoded: Auto-detect |
| BUS Eye diagram | the threshold, or the sample point (1/64 UI a step) | the other of the two |
| BUS Stream | what stops the stream, or the transcript's lines | the other of the two; with no bus decoded: Auto-detect |
| BUS Visual | none (a notice says where the packets are) | none |
| FFT, Waterfall | the marker from peak to peak, or bin by bin | the other of the two |
| Bode | the marker from point to point | the delta reference, on / off |
| Sound | the readout's page | the page's action |
| MEASURE | the cursor chosen | the other cursor; cursors off: the time cursors on |
| COMPARE | the row | the row's action, written on the row |

Adjust starts on a view's first job whenever the workspace or view changes and when a sheet has been
open.

MEASURE's cursors stay on the signal: a time cursor keeps its time from the trigger, a volts
cursor its volts at the tip (spec 07 §10.2), so changing TIME/DIV, V/DIV, the offset, the trigger
position or the zoom (in BUS or anywhere else) and coming back finds them on the same edges and
levels, `Δt` and `ΔV` unchanged. A single slow detent (150 ms or more after the last) moves a cursor a
thousandth of the screen at the scale shown, a quick turn a hundredth a detent; a cursor off the screen
shows as an arrow at its side and the first step brings it in from there.
Leaving the BUS eye (another view, or another workspace) ends its full-rate lease at once: the raw read
in flight for it is abandoned and the packet list comes from the next live capture.

The marker back to the largest peak (Bode: following the sweep) is the VIEW sheet's Marker row
(`view.marker`, action Largest peak / Follow sweep); zeroing the statistics is the MEAS sheet's
Statistics row (`meas.stats`, action Zero).

Stepping conventions and constants:

- **TIME/DIV / V/DIV are stepped knobs**: one detent = one ladder index, several in one read as many. CW
  (dir=+1) → faster tdiv / smaller V/div, as the printed arcs show ("S ... nS", "V ... mV").
  The tdiv ladder + boot band are injected via the constructor (§2); the V/div ladder is in §9.
- **POSITION / TRIG LEVEL / ADJUST / HORIZ POSITION are continuous**: apply `dir * step * magnitude`
  (§5.3), clamped to the setting's range.

  **Offset (position) DAC** — the centre (0 V) seed is the **calibrated per-(channel, V/div) zero**: the
  cal RAM record field `+0x12` (i16 live offset-zero code, boot-default `0x27ef` = `10223`; with the
  boot-default cal table `+0x12` equals `+0x08` for every record — see calibration spec 10 / 06 §5.2). `10600` is only the
  **uncalibrated fallback** centre (the reference implementation still hardcodes `10600`; cal-RAM
  wiring is an open item). The knob steps 0.2 displayed divisions a step at every V/div;
  higher code → lower mean.

  **Trigger level DAC** — code assembled and written by the owner (§8.4). Constants (the measured
  global fit, constant across the V/div ladder; the front end's per-detent calibration replaces it
  once pushed):

  | Constant | Value | Meaning |
  |---|---|---|
  | `trigCenter` | `31437` | 0 V threshold |
  | `trigStep` | `40` codes at 1 V/div, scaled by the source's V/div (at least 1 code) | ≈ 0.044 V @1 V/div: a detent where the 1-2-5 step would be finer than two steps of the level's grid |
  | `TrigCodeMin` | `1` | ≈ +34.5 V (the full 16 bits: the SRAM images trigger on sample codes) |
  | `TrigCodeMax` | `65535` | ≈ −37.4 V |
  | slope | `−911` codes/V | **higher threshold → lower code** |

  Sign: CW (dir=+1) **raises** the level, which **lowers** the code:
  `nc = trigCode − dir*step*steps`, clamped to `[TrigCodeMin, TrigCodeMax]`.

- **Startup discipline:** seed all shadow state to the inherited boot detents but drive **nothing** at
  startup (no front-end / offset / level write) — the inherited boot analog range and engine band
  stay untouched until the user turns a knob. The initial LED word (§8) is the one exception and is
  pushed at startup.

### 7.4 Remote control

`/api/panel` injects a button or knob event by its core name (§7) and also takes typed entry into the LCD's
current context (`{"type":{"text":"1.25V"}}`: the highlighted row, the byte picker or the match editor) or
into a row by id (`{"set":{"row":"trig.level","text":"1.25V"}}`). `GET /api/sheets` is the whole settings
model (tabs, rows with stable ids, kinds, options or ranges, values, availability, help); `POST
/api/sheets/set` and `/api/sheets/action` change a row or run an action through the same setter as the knobs
and F-keys, validated and clamped alike, answering `{ok, value, text, error}` with a readable error. A
remote change never opens, moves or closes anything on the LCD; a one-line `REMOTE` note confirms it for 1.5
s (the SYS tab turns these off). `/api/status` carries the panel snapshot (workspace, view, sheet, F-key
labels as drawn, tool line, notice, picker, view list, review, lamp word, `Seq`) and `GET
/api/panel/wait?seq=N&timeout_ms=T` long-polls it (at most 10 s). `{"workspace":"bus"}` and `{"again":true}`
on `/api/panel` are the workspace keys for the phone remote: they switch the workspace or show its next view
whatever the LCD shows, a sheet open there staying as it is (spec 11 §8). A number row's presets run through
`/api/sheets/action` by their labels.

A remote's change runs on the panel goroutine, ordered with the knobs and keys, and its answer says what it
did, measured there: the ids of the rows whose value it changed (a timebase counts at once, though the
engine applies it at its next capture; `workspace` when it switched the workspace), the notice it raised and
the sheet values' count after it (`SheetsSeq`). An Autoset it starts is named; when the sweep ends the
snapshot names it as the last one done with the rows it changed. A key or knob sent with `"remote":true`
runs the same way and is answered once it has run; it ends an Autoset that sweeps and then does
its job (as the panel's own keys do), and it never works the LCD's menus: the menu keys and F-keys are refused, the S/DIV, Adjust and
Position turns and the Adjust and Position pushes (any key or knob with `"nomenu":true`) wait while a menu
is open there (the S/DIV push only zooms, so it runs), and the Adjust push is refused where it would open
one (BUS's byte picker; the phone does that job itself). The snapshot leaves out live texts, so a remote is
not woken on every frame: the highlighted row of an action is sent without its status text (a mask test's
counts), and COMPARE's again names the key's job, not the trigger's stability.

### 7.5 Screen saver

Two SYS rows set it (ADR-SCREEN-SAVER), both counted from the last input: **Screen saver** (Off, 1, 2,
5, 10, 15 or 30 min, 1 h; factory 15 min; F1..F5 offer Off, 5, 15, 30 min and 1 h) and **Screen off**
(Off, 5, 10, 15 or 30 min, 1, 2 or 4 h; factory 1 h; F1..F5 offer Off, 15, 30 min, 1 and 2 h). After
the Screen saver time the LCD shows only a small live scope drifting over black (spec 07 §10.5); after
the Screen off time it is black with gpio7 low (§10.1). A Screen off shorter than the saver goes
straight to black.

Input is anything run on the panel goroutine: the scope's keys and knobs, and for the API every
`/api/panel` and `/api/sheets` change (the phone remote, the web's keys), the web's Clear mask and SCPI
`*RST`. A key or knob on the scope that finds the screen asleep only wakes it, and so does any key or
knob in the 0.5 s after it, so a knob turned to wake the screen does not also change a setting. A
remote input wakes the screen and also does its job. The web page's own controls (`/api/set`) are not
input: they change the engine directly, and the page renews its leases on timers. While the screen
sleeps the scope keeps acquiring, analysing and driving its lamps. `/api/status` names the state
(`Screen`: `on`, `saver`, `off`). The rows belong to the instrument: the settings file keeps them,
while the setup memories leave them out and their recall and Default Setup leave them as they are.

---

## 8. Panel LEDs — CS3 latch

The status LEDs are driven by writing a single 16-bit shadow word to a CS3 latch over the GPMC bus.
This is CPU-driven; it must be flushed by the bus owner at the frame boundary (§2), never from the
panel goroutine.

### 8.1 Strobe sequence (order is mandatory; single-owner, one indivisible burst)

§8.1 is the sequence the **bus owner** performs when it services a `SetLEDs(word)` request during its
frame-boundary flush. Emit it as **one indivisible 4-write burst** — do not split it across FSM
iterations, and do not collide the strobe with any other CS3 write. In particular the LED strobe and
the offset-DAC flush (`0x10/0x30`) both happen at the **frame boundary**, so serialize them: complete
one before starting the other; never interleave their individual CS3 writes. The **trigger-level**
flush is *not* at this site — it is applied at the bus-idle **Arm boundary** (§8.4), a separate flush
point — so it never shares the strobe window. A concurrent or interleaved strobe corrupts the latch;
a stray CS3 access during a halt window collapses the engine.

Write, in this exact order, on CS3:

1. `WriteRegCS(3, 0x0b, 0)` — strobe low (FPGA `0x20100016`)
2. `WriteRegCS(3, 0x0a, word >> 8)` — high byte (FPGA `0x20100014`)
3. `WriteRegCS(3, 0x09, word & 0xff)` — low byte (FPGA `0x20100012`)
4. `WriteRegCS(3, 0x0b, 1)` — strobe high → latches the word

The `0x0b=0` leading strobe is required; omitting it means the latch never captures the word.

### 8.2 Bit → LED map

The bit map is spec 02 §7.5 (the corroborated PCB wiring: `0x0010` CH1, `0x0020` MATH, `0x0040` CH2,
`0x0080` REF, `0x0002` CURSORS, `0x0004` INTENSITY/ADJUST, the mid-byte menu lamps and the high-byte
RUN/STOP/SINGLE bits). There is no TRIG'd lamp: trigger-armed is an on-screen indicator.

The panel drives twelve lamps, each with one meaning — the key's function is in use — whether a sheet
is open or not:

| Bit | Lamp | Lit while |
|---|---|---|
| `0x0010` | CH1 | CH1's trace is shown |
| `0x0040` | CH2 | CH2's trace is shown |
| `0x0020` | MATH | a math trace is on |
| `0x0080` | REF | REF A or REF B is shown |
| `0x0002` | CURSORS | the cursors are on |
| `0x0100` | MEASURE | readouts are on (one or more chosen) |
| `0x0200` | ACQUIRE | the acquisition is not Normal, or super-res is on |
| `0x0400` | DISPLAY | a view other than Y-T, or persistence |
| `0x0800` | SAVE/RECALL | the settings are those last saved to or recalled from a setup slot |
| `0x1000` | UTILITY | a bus is decoded |
| `0x2000`/`0x4000` | RUN/STOP | green running, amber (both) waiting for a trigger (Normal or Single), red stopped |
| `0x8000` | SINGLE | a single capture is armed |

- The softkey firmware lit MATH, REF and CURSORS on this board from these bits. INTENSITY/ADJUST stays
  **dark**: no firmware has lit it, so its lamp is not confirmed.
- RUN/STOP is one bicolor LED: `0x2000` = green, `0x4000` = red; both set (`0x6000`) = amber.
- Writing `0xFFFF` is a lamp-test (every LED on).
- The panel computes the word from the state, latches it only when it changes, and re-syncs it on its
  40 ms tick, so the lamps follow engine-side changes (a single self-stopping, SCPI or the web
  toggling run) without a key press. Set/clear the bit(s) in the shadow and flush once per change
  (not per bit) to avoid intermediate visible states — the strobe latches the whole word.
- This clone's wiring does **not** follow any presumed internal LED index order — use spec 02 §7.5,
  not an index guess.

**Trap:** this must be a single-owner flush like every other CS3 write. Treat a non-effect as harmless
(on a differently-wired board the latch may be MCU-owned); either way it must never disturb the
engine.

### 8.3 Offset-DAC flush sequence

When the owner services a dirty `SetOffsetDAC(ch, code)` at the frame boundary, it writes the 16-bit
code low byte then high byte (the high byte self-latches — no separate strobe), then re-asserts the
CS1 run word so the front-end change leaves the engine coherent:

1. `WriteRegCS(3, lo, code & 0xff)` — CS3, `lo` = `0x10` (CH1) or `0x11` (CH2)
2. `WriteRegCS(3, hi, code >> 8)` — CS3, `hi` = `0x30` (CH1) or `0x31` (CH2); latches
3. `WriteReg(0x35, runWord)` — CS1 selector `0x35` = the **run word**, `runWord` = `0x0001`
   (free-run/AUTO) or `0x0003` (armed/NORM)

Note: the CS1 selector `0x35` (run word) is a **different register** from the CS3 level lane-B high
byte, also numbered `0x35` (§8.4) — different plane, do not conflate. Higher code → lower mean; a bare
offset write without the run-word re-assert can leave the engine incoherent.

### 8.4 Trigger-level flush sequence (Arm-boundary)

Unlike the LED/offset flushes, the trigger-level flush is applied at the **bus-idle Arm boundary** (not
armed+filling). When the owner services a dirty `SetTrigLevel(code)`:

1. **Level quad** — write the **same** 16-bit code to both comparator lanes, low byte then high byte
   (the high byte self-latches):
   - `WriteRegCS(3, 0x14, lo)` — lane A low
   - `WriteRegCS(3, 0x34, hi)` — lane A high (latches lane A)
   - `WriteRegCS(3, 0x15, lo)` — lane B low
   - `WriteRegCS(3, 0x35, hi)` — lane B high (latches lane B)
2. **Full engine re-arm** — re-anchor the comparator to the new reference (the frame loop does not
   self-heal a bare level poke):
   - `WriteReg(0x00, 0x80)` twice
   - then arm: `WriteReg(0x21, 0xC0)` twice → `WriteReg(0x57, 0x0001)` → `WriteReg(0x57, 0x0000)` →
     arm-settle delay → `WriteReg(0x21, 0xC3)`

A bare `0x14/0x34` poke off this boundary **black-screens** the display. The safety is
serialization + the inherited fd + Arm-boundary timing + the following re-arm — not a latch strobe.

---

## 9. Analog V/div front-end (off-bus)

The analog vertical range is set over spidev, which is **not** on the GPMC bus, so the panel drives
it directly and concurrently (no owner round-trip). The full calibration and coupling story is in
`06-vertical-and-analog.md`; the panel-relevant transport, layout, and constants are reproduced here
so the front-end can be driven from this spec.

### 9.1 SPI transports and configuration

Open both **fresh** with `O_RDWR` (they are not the GPMC/fpga_key inherited-fd class), configure once,
never close while running.

**`/dev/spidev1.0` — coarse relay word.** Config ioctls (each: request code, value):

| ioctl | Request code | Value |
|---|---|---|
| `SPI_IOC_WR_MODE` | `0x40016b01` | `3` (mode 3, CPOL=1 CPHA=1) |
| `SPI_IOC_WR_BITS_PER_WORD` | `0x40016b03` | `0x18` (24 bits) |
| `SPI_IOC_WR_MAX_SPEED_HZ` | `0x40046b04` | `0x000493e0` (300 kHz) |

Each write is a single 24-bit word sent as one `spi_ioc_transfer` via `SPI_IOC_MESSAGE(1)`
(`0x40206b00`): `tx_buf=&word, rx_buf=0, len=4, bits_per_word=0x18, speed_hz=300000`, MSB-first.

**`/dev/spidev1.1` — fine gain DAC.** Config ioctls:

| ioctl | Request code | Value |
|---|---|---|
| `SPI_IOC_WR_BITS_PER_WORD` | `0x40016b03` | `8` |
| `SPI_IOC_WR_MODE` | `0x40016b01` | `3` (mode 3) |
| `SPI_IOC_WR_MAX_SPEED_HZ` | `0x40046b04` | `300000` |

Each gain update sends **two separate single-byte transfers** (not one 2-byte transfer), each its own
CS-framed `spi_ioc_transfer{tx_buf=&code, len=1, bits_per_word=8}` via `SPI_IOC_MESSAGE(1)`. There is
**no address/command byte** — the raw 8-bit code is the whole payload; the channels are distinguished
only by order: **CH2 byte first, CH1 byte second.** Both channel codes are re-sent on every change.

### 9.2 Relay word layout

24-bit, little-endian: `word = byte0 | (byte1<<8) | (byte2<<16)`, where `byte0` = CH1 control byte,
`byte1` = CH2 control byte, `byte2 = (trigCoupling<<4) | (trigSrc<<2)`.

Per-channel control byte:

| Bit | Meaning | Notes |
|---|---|---|
| 0 | Bandwidth limit | **1 = full BW**, 0 = 20 MHz limit |
| 1 | GND coupling select | the relay works when the absolute word is emitted (spec 06 §6); the firmware keeps coupling a display transform |
| 2 | **Coarse V/div range** | **1 = attenuated/high range** (500 mV/div…10 V/div), 0 = sensitive/low range |
| 3 | DC coupling select | selects a DC offset-cal entry, not a coupling cap |
| 5 | Constant enable | always 1 |
| 7 | CH2 base preload | CH2 byte base `0xA0`; CH1 byte base `0x20` |

`byte2`: `trigCoupling` high nibble = `0x7` for DC; `trigSrc` = 0 (C1) / 1 (C2) / 2 (EXT).

### 9.3 V/div ladder (constants)

12 detents per channel, 1-2-5:

| idx | V/div | Coarse range bit2 (`idx≥7`) | Gain-DAC code |
|---|---|---|---|
| 0 | 2 mV | 0 | 146 |
| 1 | 5 mV | 0 | 146 |
| 2 | 10 mV | 0 | 146 |
| 3 | 20 mV | 0 | 63 |
| 4 | 50 mV | 0 | 25 |
| 5 | 100 mV | 0 | 12 |
| 6 | 200 mV | 0 | 6 |
| 7 | 500 mV | 1 | 115 |
| 8 | 1 V | 1 | 57 |
| 9 | 2 V | 1 | 28 |
| 10 | 5 V | 1 | 11 |
| 11 | 10 V | 1 | 6 |

- `rangeHi = (vIdx ≥ 7)` — the coarse relay bit2 is set for the attenuated high-V/div detents.
- `gainCode` per detent is the table above (CH2 shares it). idx 0/1 are below the analog floor and
  reuse idx 2's code (146); the display digital-zooms below 10 mV.
- **`BootVdivIdx = 8` (1 V/div).** Seed both channels' `vIdx` here; do **not** drive the front-end at
  startup (leave the inherited boot analog range until the user turns the knob).

### 9.4 Drive rules

- **Absolute writes only.** For every detent change, rebuild the *full* relay word (bit2 for the
  target detent) and re-send *both* gain-DAC bytes, so the gain is deterministic regardless of the
  prior detent. A relative/partial write makes the gain history-dependent and can collapse the
  untouched channel's gain.
- **Order per `SetVdiv`:** set + emit the relay word → **settle ~400 µs** → set + emit both gain bytes
  (CH2 then CH1).
- **Seed both channels' shadows to the boot detent at open without emitting.** The first user V/div
  change then re-emits both channels' correct codes. An unseeded 0 code on the untouched channel would
  collapse that channel's gain the first time the DAC is emitted.
- A relay-only front-end (gain DAC unavailable) is acceptable — coarse range works, fine trim off.

Because these writes never touch the FPGA config port (`0x2010000e` / nCONFIG), they cannot disturb
CONF_DONE or the engine — that is why they are safe off the bus.

---

## 10. Panel outputs — discrete GPIO & eHRPWM (off the GPMC bus)

Besides the FPGA LED latch (§8) the panel drives three non-FPGA outputs: two AM335x GPIO lines and one
eHRPWM channel, all through `sysfs` (write-file / `system()` echo). They are **not** FPGA registers and
never touch the acquisition register space or the `nCONFIG` config port — do not model them as such.

### 10.1 `gpio7` — LCD display / backlight enable (load-bearing)

Kernel global GPIO **7** is the **LCD display-enable / backlight** line: with it low the screen stays
dark, so the firmware **must drive it high to light the panel**. It is already exported and set at boot,
so a `echo 7 > /sys/class/gpio/export` a second time returns **EBUSY** — do **not** re-export. The
boot sequence (reproduce only the parts not already done) is:

```
echo 7   > /sys/class/gpio/export          # already done at boot → skip (EBUSY if repeated)
echo out > /sys/class/gpio/gpio7/direction
echo 1   > /sys/class/gpio/gpio7/value     # 1 = display ON; 0 = dark
```

It is the panel's only light control. The screen saver (§7.5) drives it low after the Screen off time,
once a black frame is up, and high again on the next input, once the picture is; the app also drives it
high when it stops. Measured with the Shelly plug, the scope draws 22.3 W with it high and 20.8 W with it
low. The kernel's `tlc59108-bl` backlight device (`/sys/class/backlight`, brightness 0..255) is not
wired to this panel: brightness 0 leaves the draw at 22.3 W.

### 10.2 `gpio113` — trigger-event pulse (no panel indicator)

Kernel global GPIO **113** is a pulsed notification line (rear trigger-out / internal), **not** a
front-panel lamp. It has **no export call** in the boot firmware, so a clean-room app must export and
set direction itself once before writing a value:

```
echo 113 > /sys/class/gpio/export
echo out > /sys/class/gpio/gpio113/direction
```

A trigger "event" pulse is a back-to-back clear then set (a 0→1 edge):
`echo 0 > .../gpio113/value` then `echo 1 > .../gpio113/value`.

### 10.3 eHRPWM `run` pulse — acquisition repetition gate

The eHRPWM module `ehrpwm.0` channel 0 is driven via `sysfs`. Its role is most likely the **live/roll
acquisition repetition gate** (killing the boot firmware freezes the live ADC because nobody re-issues
`echo 1 > run`), not a beeper. A clone that drives its own acquisition engine (§2) does not
need it.

```
sysfs base: /sys/devices/platform/omap/ehrpwm.0/pwm/ehrpwm.0:0/{request,period_freq,duty_percent,run}
init:  echo 1 > request ; echo 10000 > period_freq ; echo 50 > duty_percent   # 10 kHz, 50% duty
pulse: echo 1 > run   (then echo 0 > run after the interval)
```

`period_freq` is a target frequency in Hz taken verbatim (`10000` = exactly 10.000 kHz, independent of
TBCLK); `duty_percent` is 0..100.

### 10.4 Demo/simulation gate

The boot firmware **skips** the `gpio113` pulse and the eHRPWM `run` pulse when a demo/sim flag is set
(`[state+4] == 1`). A faithful clean-room app / emulator must replicate this gate, or it emits pulses in
contexts where the stock firmware suppresses them.

---

## 11. Load-bearing constraints (summary)

1. **Reuse the inherited `/dev/fpga_key` fd**; a fresh open EFAULTs. Never close it. Never read data
   from it (it carries none) — it is a SIGIO source only.
2. **Matrix read and every CS3 latch/DAC write are GPMC operations** and must go through the single
   bus owner at the frame boundary — never a concurrent goroutine, never during a capture-halt window.
3. **The LED strobe is one indivisible 4-write burst** at the flush site, not interleaved with the
   offset/level CS3 flushes and not split across FSM iterations (§8.1).
4. **The offset DAC write must be followed by a CS1 run-word (selector `0x35`) re-assert** (§8.3); the
   trigger level write is a **4-write quad + full engine re-arm at the bus-idle Arm boundary** (§8.4). A
   bare write of either black-screens the display.
5. **Decode knobs on every read**, the 40 ms re-sync tick's too: a read takes the detents it reports,
   and one that ignores them loses them.
6. **The 40 ms re-sync is mandatory** on the SIGIO path because SIGIO is non-queued; a coalesced
   dropped release edge otherwise leaves a button stuck down.
7. **One knob per interrupt**, chosen by fixed priority — accumulating per-selector deltas
   cross-couples channels.
8. **Read `0x69` once per interrupt**; it is a stable per-detent count, not a decaying pulse (§5.3).
9. **Analog V/div writes are absolute** (full relay word + both gain bytes) and off-bus; seed shadows
   without emitting at open; settle the relay ~400 µs before the gain DAC.
10. **Never write the FPGA config port** (`0x2010000e`) at runtime from any panel path.
11. **Clear/seed reused decoder shadow state** (the baseline matrix) at startup so the first interrupt
    produces no spurious press.
