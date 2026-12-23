# 07 — Display and Rendering

The renderer turns one frozen acquisition frame into an 800×480 RGB565 image on the
panel. It is a pure consumer: it reads a frame **copy** the acquisition owner already
drained and handed off, and it **never touches the GPMC bus, the FPGA registers, or any
capture state**. Everything in this document runs on the render/consumer worker; the
acquisition owner is the only writer of the frame data described here.

The `Frame` and `Arena` types are **shared with the acquisition-engine spec**
([03-acquisition-engine.md](03-acquisition-engine.md)), which owns their production side;
their normative Go definitions are reproduced here (§2.1, §3) so the renderer is buildable
from this document alone. This document defines only what the renderer reads from a frame
and how it paints; the buffer-sharing / read-only boundary is specified in 03.

---

## 1. Panel geometry and pixel format

| Property | Value |
|---|---|
| Visible resolution | **800 × 480** (`W=800`, `H=480`), origin top-left |
| Pixel format | **RGB565, little-endian** (2 bytes/pixel) |
| Virtual resolution | **800 × 960** — two stacked 800×480 pages (double-buffered) |
| Device | `/dev/fb0` |
| Page bytes | `800 × 480 × 2 = 768000` per page |

RGB565 packing: `pixel = (R>>3)<<11 | (G>>2)<<5 | (B>>3)`. Red and blue keep their top
5 bits, green its top 6. Reference values: `RGB(0xFF,0,0)=0xF800`, `RGB(0,0xFF,0)=0x07E0`,
`RGB(0,0,0xFF)=0x001F`.

### 1.1 Framebuffer open and mapping

Open `/dev/fb0` with a **fresh** `O_RDWR` open — `syscall.Open("/dev/fb0", O_RDWR, 0)`.

> **Trap — the framebuffer fd is NOT inherited.** Unlike the GPMC bus fd and
> `/dev/fpga_key` (both of which MUST reuse the inherited boot fd because a fresh
> open EFAULTs post-takeover), `/dev/fb0` is a standard character
> device: a normal fresh open works. Do not attempt to inherit it.

Read `yres_virtual` from `/sys/class/graphics/fb0/virtual_size` (format `"xres,yres"`);
default to `2×480 = 960` if unreadable. Then:

- mmap length = `800 × yres_virtual × 2` bytes, `PROT_READ|PROT_WRITE`, `MAP_SHARED`.
- `pages = yres_virtual / 480` (minimum 1).

### 1.2 Virtual height and page flipping

The renderer draws into an in-memory **back buffer** of exactly one page (`800×480×2`
bytes). `Present` (a method of the framebuffer surface implementation — see §1.3, **not**
of the renderer) makes the back buffer visible:

1. **Page-flip path (preferred, tear-free).** Requires `pages ≥ 2` and a working pan
   ioctl. Copy the back buffer into the **hidden** page (`page = 1 - cur`), never the
   page currently scanned out, then pan the panel to it. This guarantees the scanned-out
   page is never written mid-frame, so there is **no tearing**.
2. **Copy-all fallback.** If panning is unavailable, copy the back buffer into **every**
   page. Frames are complete but this writes the live page, so it may tear.

Pan is attempted two ways, in order (some drivers only honour one):

| ioctl | value | notes |
|---|---|---|
| `FBIOGET_VSCREENINFO` | `0x4600` | read `fb_var_screeninfo` (160 bytes on 32-bit ARM) into a cached buffer |
| `FBIOPAN_DISPLAY` | `0x4606` | primary pan; set `yoffset` (byte offset 20) = `next × 480` first |
| `FBIOPUT_VSCREENINFO` | `0x4601` | fallback; set `activate` (byte offset 84) = `0x80` (`FB_ACTIVATE_FORCE`), issue, then clear `activate` back to 0 |

`fb_var_screeninfo` field offsets used: `yres_virtual` at byte 12, `yoffset` at byte 20,
`activate` at byte 84.

**Trap:** there is one live logical page from the renderer's point of view. The double
page exists purely so `Present` can flip rather than overwrite the live scanout. The
renderer must always draw a **complete** frame into the back buffer before `Present`;
there is no partial/incremental update.

### 1.3 Surface interface

The renderer draws through a narrow, backend-agnostic surface so the **same** renderer
runs pixel-identically against the real `/dev/fb0` mmap and an in-memory test surface
(`render.Canvas`):

```
Format() hal.PixelFormat     // how a Color is stored (RGB565 here)
Metrics() *Metrics           // the screen's layout table; its W and H are the surface's size
SetPixel(x, y int, c Color)  // write one pixel; out-of-range (x,y) ignored
Fill(c Color)                // paint the entire surface one colour
At(x, y int) Color           // read back a pixel; out-of-range returns Transparent
```

The surface implementation is responsible for clipping out-of-range coordinates, for storing a
colour in its format (§1) and for the little-endian byte layout in the mmap (low byte first).
`Present()` and page-flipping (§1.2) are methods of the concrete framebuffer surface — **the
renderer never calls `Present`**; the display loop (§2) does.

Keeping the renderer behind this interface is load-bearing: it is what lets an in-memory
surface back the renderer for verification without hardware.

### 1.4 Cold panel bring-up

Bring-up runs once at start before any render, and is a prerequisite for `/dev/fb0` to
exist. It has three ordered stages:

1. **Load the LCD-controller driver stack**, in this exact order (the `da8xx-fb` driver
   depends on the three `cfb*` helpers and **must load last** — loading it first fails):

   ```
   insmod cfbcopyarea.ko
   insmod cfbfillrect.ko
   insmod cfbimgblt.ko
   insmod da8xx-fb.ko      # creates /dev/fb0
   ```

2. **Enable the panel via GPIO7** (AM335x GPIO bank 0, bit 7 — the LCD display-enable /
   panel-power line; driving it low blanks the panel, high lights it), through the sysfs
   GPIO interface:

   ```
   echo 7   > /sys/class/gpio/export
   echo out > /sys/class/gpio/gpio7/direction
   echo 1   > /sys/class/gpio/gpio7/value
   ```

3. **Open and map `/dev/fb0`** (§1.1): fresh `O_RDWR` open, then mmap
   `800 × yres_virtual × 2` bytes `PROT_READ|PROT_WRITE`, `MAP_SHARED`.

The panel geometry/timing is compiled into `da8xx-fb.ko`'s platform data (no app-level
mode string): panel type `HANSTAR_HSD070IDW1_A`, **800×480**, RGB565 (16 bpp), stride
**1600**, pixel clock **30.000 MHz**, mode `800x480-52`, refresh **≈52.16 Hz**, virtual
**800×960** (double-buffered by y-pan). There is no firmware brightness/dimming control —
GPIO7 is a binary on/off with no brightness register; the panel runs at full backlight.

---

## 2. Display loop

The display loop (`open-dso-core/scopeapp/display.go`) is the one consumer of published frames. Each
pass it

1. takes the newest published frame, or keeps the one it holds;
2. runs the workspaces' analysis on a frame it has not seen (`OnFrame`, §10.6) and builds the
   display state (`render.HUD`: the settings shown, the trigger's state and the view snapshot of the
   panel controller, §10.3);
3. compares a signature of all that with the last picture's. When nothing visible changed it draws
   nothing, and waits for a frame, an input (looked for every 4 ms) or at most 20 ms. When only the
   loading indicator moved it draws that slot alone;
4. else calls `render.Render` for a complete picture in the back buffer, and then `Present`.

**Pace.** The loop ticks at the board's render period (the tuning knob `render_ms`: 2 ms on the SRAM
images, 120 ms on the boot image) and puts up at most one picture per panel refresh (1/52 s). The
renderer shares the single ARM core with the acquisition owner, the panel worker and the web server,
so a governor looks every 250 ms at the engine's frame rate, the pictures drawn and the core's load:

- without a web page watching, the panel gets a picture per refresh; while it falls behind the
  engine's frames on a busy core, each capture waits for the display to take the last frame, at
  most 50 ms;
- with a web page watching, and the engine under 61 frames a second on a busy core, the time between
  pictures grows in 2 ms steps, to 50 ms at most; after that a computed spectrum is kept for up to
  50 ms. With room again (64 frames a second, or the core less than 85 % busy) both come back.

While the picture is drawn the loop holds the owner's quiet lock, which keeps the drawing out of a
record's read. While the engine loads an image or a full record, and while AUTO searches, the loop
draws at most every 250 ms. The stream's transcript is drawn at most ten times a second.

No published frame is **not** an error: a quiet NORM display holds its last frame. The renderer
draws the held frame; it must not blank or flash. The frame's state text and the dimmed traces say
that it is an earlier one (§7).

**Frame ownership.** Taking a frame swaps the newest ready frame into the consumer's private slot
under a microsecond mutex (a RAM pointer swap, never a bus operation). The renderer then owns that
slot until the next take; the acquisition owner cannot mutate it. The renderer must therefore never
keep a frame pointer from one pass to the next.

### 2.1 Arena (triple buffer)

The arena is a lock-based **triple buffer** of three preallocated `Frame`s with
drop-newest backpressure. The producer fills its private `write` slot with **no lock
held** (the ~1 ms drain), then swaps it into `ready` under a microsecond critical
section; the consumer swaps `ready` into its private `read` slot the same way. Producer
and consumer never touch each other's private slot, so there is no tearing and the
producer never blocks on the ~50 ms render. The mutex guards only the RAM pointer swap —
it is never on the GPMC bus.

```go
type Arena struct {
    mu    sync.Mutex
    write *Frame // producer's private fill slot
    ready *Frame // most-recent completed frame (nil until first publish)
    read  *Frame // consumer's private slot
    dirty bool   // ready holds a frame not yet consumed
    gen   uint64 // publish generation (fps / liveness token)
}

func NewArena(cols int) *Arena {
    return &Arena{write: newFrame(cols), ready: newFrame(cols), read: newFrame(cols)}
}

// Producer returns the producer's private fill slot to drain into.
func (a *Arena) Producer() *Frame { return a.write }

// Publish makes the just-filled producer slot the newest ready frame (drop-newest).
func (a *Arena) Publish() {
    a.mu.Lock()
    a.write, a.ready = a.ready, a.write
    a.dirty = true
    a.gen++
    a.mu.Unlock()
}

// Consume returns (newest ready frame, true) if one arrived since the last Consume,
// else (the consumer's last frame, false) so the renderer re-presents the held frame.
func (a *Arena) Consume() (*Frame, bool) {
    a.mu.Lock()
    if !a.dirty {
        f := a.read
        a.mu.Unlock()
        return f, false
    }
    a.read, a.ready = a.ready, a.read
    a.dirty = false
    f := a.read
    a.mu.Unlock()
    return f, true
}

// Gen returns the publish generation — advances only on a real producer hand-off.
func (a *Arena) Gen() uint64 { a.mu.Lock(); g := a.gen; a.mu.Unlock(); return g }
```

---

## 3. Frame contract (what the renderer reads)

The renderer reads only these fields of the frozen frame (full type owned by
[03-acquisition-engine.md](03-acquisition-engine.md)). All are produced and frozen by the
acquisition owner; the renderer treats them as read-only truth.

| Field | Go type | Meaning for rendering |
|---|---|---|
| `C1`, `C2` | `[]byte` | ADC sample bytes (8-bit codes). Only `[:Valid]` is this frame's data; the tail is stale. |
| `Valid` | `int` | Number of valid samples in `C1`/`C2`. **Always slice `C1[:Valid]`.** |
| `WinCols` | `int` | Display window width in **samples** — real samples spanning the full 10-division screen at this band's sample interval. |
| `EdgeX` | `float64` | Software-centred trigger crossing position (sub-sample) within `C1[:Valid]`, or **`< 0`** when the frame is a flat rail (no edge). |
| `Interp` | `bool` | When true, linear-interpolate the windowed samples across panel columns. When false, use nearest sampling. |
| `IsEnv` | `bool` | When true, render the min/max **envelope** instead of a line trace (slow/roll bands only). |
| `EnvCols` | `int` | Number of `(min,max)` column pairs in the envelope (equals 800). |
| `EnvMin`, `EnvMax` | `[]byte` | Per-display-column min/max ADC codes, stored **planar channel-major**: `channels × EnvCols` entries, channel `ch` occupying `[ch·EnvCols : (ch+1)·EnvCols]`. Valid only when `IsEnv` and `len(EnvMax) ≥ channels·EnvCols`. |

**Load-bearing trap — stale envelope flag.** The arena frame buffers are reused
round-robin. `IsEnv`/`EnvCols`/`EnvMin`/`EnvMax` are set **only** on slow/roll envelope
frames. The real-time (native-fast + decimated) and probe producers **must explicitly
clear `IsEnv=false` and `EnvCols=0`** on the buffer they fill, every frame. If they do
not, a leftover envelope from a previously-visited slow band rides along in the reused
buffer and the renderer takes the envelope FILL branch (§6) on fast-band frames — the
symptom is a **solid rail-to-rail block over the left of the plot** instead of a
clean line trace. This is a producer-side requirement, but the renderer checks `IsEnv` first,
which makes clearing mandatory.

### 3.1 Normative Go definition

```go
type Frame struct {
    C1, C2 []byte // capacity = arena cols; only [:Valid] carries this frame's samples

    Seq       uint64  // monotonic capture sequence (advances only on a real drain)
    Triggered bool    // comparator anchored the frame this cycle
    TrigPos   uint16  // HW trigger index latched with the frame
    Coherent  bool    // done gate asserted AND the record filled to depth
    HaltOK    bool    // the engine really stopped filling after the capture-halt
    Post46    uint16  // fill counter sampled right after the halt (small/frozen)
    Ptp       int     // C1[:Valid] peak-to-peak (flat rail ~2-5; a real edge ~150)
    Valid     int     // number of samples this frame drained; slice C1[:Valid]
    WinCols   int     // display window in samples (10 divisions at this band)
    EdgeX     float64 // software-centred crossing over C1[:Valid], or -1 (flat rail)
    Interp    bool    // renderer linear-interpolates the windowed samples

    IsEnv          bool   // envelope (min/max) render selected (slow/roll bands)
    EnvCols        int    // number of (min,max) column pairs per channel (= 800)
    EnvMin, EnvMax []byte // planar channel-major, len >= channels*EnvCols when IsEnv
}

// newFrame allocates one frame; EdgeX defaults to -1 and Valid to cols (a full record).
func newFrame(cols int) *Frame {
    return &Frame{
        C1: make([]byte, cols), C2: make([]byte, cols), Valid: cols, EdgeX: -1,
        EnvMin: make([]byte, envDisplayCols), EnvMax: make([]byte, envDisplayCols),
    }
}
```

`WinCols` and `Valid` default to `cols`; `EdgeX` defaults to `-1`. C1/C2 are the hi/lo
bytes of the drained round-robin word (one byte per channel per sample).

---

## 4. Draw sequence

`render.Render(canvas, frame, hud, live, persist...)` draws one complete picture. The layout is worked
out first, from the display state and the panel's metrics (`Metrics800x480`); every part draws inside
its own rectangle. The colours in this document are the token names of §8, the faces those of §10.0.

1. **Lay out** (`shellLayout`): the rows of the head, the pane, the sub-bar, the plot, the record bar
   and the foot, and the plot's margins (§10.1).
2. **Fill** the area left of the rail between head and foot with `plot`.
3. **A settings sheet or a review** is open: draw it with its preview, then the F-key column (§10.4).
   Go to step 8.
4. **Plot** (§5, §6): the graticule, the trigger's lines, persistence, the traces and their overlays
   (zones, mask, math, references, the decode lane), the badges, the margins' numbers and the time
   ruler. A workspace whose view is no Y-T plot draws that view here (§10.3).
5. **Pane and sub-bar** of the workspace, or the readings inside the plot.
6. **Cursor lines**, last over the plot, leaving out the dashes that would run through a text.
7. **Foot**, then the **rail**, or the F-key column where the view list or the byte picker is open.
8. **Head**, except in the focus view (§10.3).
9. **Notes** over everything (§10.5).

While the acquisition runs and the frame at hand is of another time/div than the one set, no trace is
drawn: the plot says in its middle that it is acquiring.

**Kept parts.** Head, foot, rail, pane, left and right margins and the sheet are *strips*: each is
drawn into a list of fills and glyphs (`strip.go`, at most 2048 of them). A list equal to the last
one's puts the kept pixels back instead of drawing them. The plot is a canvas of its own inside the
page (`window.go`): what is drawn in it is clipped to it.

### 4.1 Trace window centring

The display shows a `WinCols`-sample window of the record with the trigger crossing at the
trigger position (`traceWindow`):

1. `win = f.WinCols`, clamped: if `win ≤ 0` or `win > valid`, set `win = valid`.
2. `xc = f.EdgeX`, and `posFrac` = the trigger position (`TrigPosFrac`, 0.5 = centre).
3. If `xc < 0` (an untriggered frame: the engine's publish policy sends one only for a
   flat or unlocked capture), set `xc = valid/2 + (posFrac − 0.5)·win`: the screen is centred on the
   record's middle. **Do not fabricate an edge** from a marginal or noise crossing (the web's window
   does the same).
4. Zoomed (`Zoom > 1`): `win = max(win/Zoom, 8)`, `xc += ZoomOff·valid` (the pan, a fraction
   of the record) and `posFrac = 0.5`: the zoomed screen is centred on the trigger plus the
   pan. The trigger pointer, the cursors' times and their "At trigger" follow the same
   mapping.
5. Draw the trace of `c1 = f.C1[:valid]` over the window from `left = xc − win·posFrac`,
   colour `c1`, interpolation flag `f.Interp`. Draw C2 (`c2`) identically with the same window
   so the two channels stay horizontally aligned. A channel switched off is not drawn.

The engine's edge discernment uses these two helpers (`midLevel`, `centerCross` in `engine/discern.go`):

**`MidLevel(sig)`** returns `(min+max)/2` over the slice (integer), or **128** on an empty
slice.

**`CenterCross(sig, lvl, edge)`** returns the sub-sample position of the qualifying crossing
of `lvl` nearest the slice centre, or **−1** if none. `center = len(sig)/2`. Scan
`c = 1 .. len(sig)-1`; a rising crossing (`edge ≥ 0`) is `sig[c-1] < lvl && sig[c] ≥ lvl`
(falling mirrors it: `sig[c-1] > lvl && sig[c] ≤ lvl`). Among all crossings pick the one
whose index `c` minimises `|c − center|`. For the chosen `c`, the fractional part is
`bf = (lvl − sig[c-1]) / (sig[c] − sig[c-1])` when the denominator is non-zero **and**
`bf ∈ [0,1)`, else `bf = 0`. Return `float64(c-1) + bf`.

---

## 5. Graticule

10 divisions across and 8 down, drawn before the traces so that they overlay it. It spans the plot
(`w` columns, `h` rows from `y0`), whose edges are the outer division lines; the plot is what the
layout leaves (§10.1), and its divisions stretch with it.

- **Division line `c` = 0..10:** column `min(c·w/10, w−1)`, colour `grid`.
- **Division line `r` = 0..8:** row `y0 + r·(h−1)/8`, colour `grid`; the centre line `r = 4` in
  `centre`, unbroken in every scheme.
- **Minor ticks** (Y-T only): on the centre line, one at each of the 50 intervals that is no division,
  from 2 rows above the line to 2 below, colour `grid-minor`.
- **Time ruler:** on a Y-T plot the inner vertical lines end 14 rows above the plot's bottom, where the
  ruler's numbers are; the two outer ones run to the bottom.

The colour scheme chooses how the inner lines are drawn (`style.go`):

| Scheme | Inner division lines |
|---|---|
| Leaf, Copper, Fjord | unbroken |
| Flint | dots in `grid-minor`: 8 a vertical division on the vertical lines, 10 a horizontal division on the horizontal ones |
| Birch | a cross in `grid-minor` where two lines meet, 4 pixels to each side |

---

## 6. Line trace vs. envelope

### 6.1 Vertical mapping (ADC code → row)

Trace and envelope map a code of the 8-bit view to a row of the plot, higher codes higher up. The
view's centre code (`sample.Mid8`) lies on the centre line and a division is `cpd` codes (25 on the
SDS1000CML+), so eight divisions are `span = 8·cpd` codes from the plot's `top` row to its `bot` row:

```
y = bot − int(((v − Mid8)/span + 0.5) · (bot − top) + 0.5)
```

clamped to the plot. The same form serves whole and fractional codes. The volts numbers of the
margins, the trigger level, the cursors, zones and the mask use this mapping, so a number is drawn at
the place of its value.

While a protocol is decoded, the Y-T plot ends above the 38-row decode strip in every workspace: the
−4 division line lies just over the strip and the eight divisions are that much shorter, so no trace
lies under the decoded bytes. In the strip, 20-pixel-high blocks carry the decoded units (`pill`, ink
`pill-fg`; the selected packet's `pill-sel`, `pill-sel-fg`; faults in `danger-fg`), and a small
triangle in `trigger` marks a unit the match holds. When a byte wholly in view would get less than 16
pixels, a block stands for a whole packet: its number and as many of its bytes as fit.

### 6.2 Line trace (`drawTrace`)

Maps the `win`-sample window (§4.1) across the plot's `w` columns and draws a connected waveform with
a stroke 2 pixels wide.

- `left = xc - win·posFrac` — the fractional sample position of the leftmost column.
- For each column `x = 0..w−1` of the plot:
  `pos = left + x × win / w` — the fractional sample position for this column.

**Nearest sampling (`interp == false`):**
`idx = floor(pos)`; if `idx` is out of `[0, n)` skip this column (break the line);
else `y` is the row of `sig[idx]` (§6.1).

**Linear interpolation (`interp == true`):**
if `pos < 0` or `pos > n-1` skip this column; else `i = floor(pos)`,
`frac = pos - i`, `v = sig[i]·(1-frac) + sig[i+1]·frac`, and `y` is the row of `v`.
If `i+1 ≥ n` (last sample), use `sig[i]` directly.

Consecutive drawn columns are connected (`(prevX,prevY)→(x,y)`). The first drawn column, and any
column following a skipped one, is drawn alone (no connecting segment across a gap).

**Which bands set `Interp`.** The producer sets `Interp` from the `nativeFast(class, lo,
hi)` predicate, which has a **single divisor boundary at 4**:

```
Interp = (class == 0x20) || (class == 0x01) ||
         (class == 0x80 && (uint32(lo)|uint32(hi)<<16) <= 4)
```

| Sample-clock class | Divisor `lo \| hi<<16` | `Interp` |
|---|---|---|
| `0x20` (500 MSa/s, ≤200 ns/div) | any | **true** |
| `0x01` (250 MSa/s, 500 ns–1 µs/div) | any | **true** |
| `0x80` (100 MSa/s base) | `≤ 4` (≈2–20 µs/div) | **true** |
| `0x80` | `> 4` (i.e. `≥ 5`, decimated) | false |

There is **no gap band**: divisor 5 and up (all decimated `0x80` bands) is non-interpolated.

On the native-fast bands the display window is far fewer samples than the plot's columns
(e.g. 125 samples at 25 ns/div), so `Interp=true` and each column reads the window at its
fractional position and blends the two bracketing real samples. On the decimated bands
`WinCols ≥ 800`, so every column already maps to its own real sample, and nearest sampling
is used (no upsampling gap to smooth).

**Why linear, not sinc.** With `Interp=true`, nearest sampling would hold each sample flat
across ~3 columns then jump the full inter-sample code delta — visible **stair-steps** on
an edge. Connecting adjacent real samples with straight vectors (linear interpolation)
gives the smooth rise the band-limited edge actually has. `sin(x)/x` reconstruction is
**wrong** here — it rings (≈10-code overshoot) on the bandwidth-limited edge. Linear
interpolation touches only **real captured samples**; no sample is fabricated.

A roll view's samples no capture covered (`Frame.Held`: the last value held between back-to-back
captures, and the view's past before the first) are drawn in the channel colour dimmed to about
40 % (`heldColor`; the web: the same samples at alpha 0.35), so they do not read as signal;
measurements read the view's longest captured stretch (`Frame.MeasureRange`).

**Zoom into a live min/max frame.** The frame's pairs span the whole screen; zoomed until fewer of
them than plot columns are shown, a magnified bucket's pair would draw as a slope (a 1 MHz square at
200 µs/div zoomed 50× read as a slow wave). Each zoomed surface leases its stretch instead
(`Engine.LeaseViewWindow`: the scope's zoom, the web page's, in screen widths from the trigger, and
the columns that show it), and the engine reads that stretch of the same frozen capture again
(`Frame.Views`), a min/max pair per column (raw when short), placed among the frame's values
(`ViewWindow.From`/`To`). The LCD draws it in place of the frame's pairs while it covers the zoomed
window (`zoomView`), the web while it covers the shown one (`viewCovers`; it travels after the
binary frame's payload); AC coupling moves it by the whole trace's DC (`analog.CoupleDisplayBy`).
A zoom the screen's pairs still resolve (one pair every second column or more) reads nothing.
The stretches depend on the record's metadata alone, so they are read in the same request as the
screen's pairs (`Capture.RecallReadsOf`): the bus worker makes all of a frame's reads in one round
trip (`Capture.RecallRecord`), where each register access was one, and the frame waits for the
CPU a display render holds once, not once a read.

### 6.3 Envelope (`drawEnvelope`) — slow/roll bands only

For a signal far faster than the timebase, one display column spans many signal periods,
so the correct picture is a solid vertical **min..max band** per column (the peak-detect
look), not a single line. This branch runs **only** when the frame's `IsEnv` flag is set
(slow ≥ 5 ms/div and roll ≥ 100 ms/div bands). `EnvMin`/`EnvMax` hold `channels × EnvCols`
per-column `(min,max)` pairs (`EnvCols = 800`), planar channel-major, reduced by the
producer from the real drained samples of each channel (§10.7).

For each shown channel `ch`, in the channel's colour, and each column `x = 0..w−1` of the plot:
1. `c = x × EnvCols / w`.
2. `yTop` = the row of `EnvMax[ch·EnvCols+c]`, `yBot` = the row of `EnvMin[ch·EnvCols+c]` (§6.1; the
   max code is higher on screen).
3. Swap if `yTop > yBot`.
4. Fill every row `y = yTop..yBot` with the channel's colour.

Every filled pixel lies between a real captured min and max — nothing is synthesized.

---

## 7. Run state and earlier records

What the plot shows is always named: a fresh capture, an earlier one, or none.

- The head's **state text** (§10.1) says whether the scope runs, waits, is stopped or armed.
- An **earlier record** shown while a trigger waits or a Single is armed has its traces dimmed to 7/15
  of the channel colour over `plot`, its readings dimmed, and a status text: "Armed · previous
  frame", "No crossing · previous frame". A finished Single reads "Single captured · frame N".
- **Stretches no capture covered** in a roll view are drawn as in §6.2 (`heldColor`).
- The engine's **loading** work (an image or a full record) shows, once it has taken 150 ms, as a
  percentage and a 2-pixel progress bar in the head, or beside the text line of the focus view.

---

## 8. Colours

Every colour is a **token** of the palette the LCD and the web page share. The single source is
`open-dso-core/design/tokens.json`; `go generate ./design` makes `palette_gen.go` (the LCD's) and
`tokens.css` (the web's) from it, and a test holds them equal to it. The renderer looks tokens up by
name (`tok`); it holds no colour values of its own.

A **skin** is a set of token colours: one scheme in one mode, with or without colour-blind traces.

| Choice (VIEW tab) | Values | Factory |
|---|---|---|
| Colours | Leaf, Flint, Birch, Copper, Fjord | Flint |
| Mode | Night, Day, High contrast, Dark room | Night |
| Colour-blind traces | Off, On | Off |
| Typeface | Standard, Mono, Serif, Condensed, Rounded | Condensed |

A skin changes colours, the graticule's strokes (§5) and the way a selected item is painted, never a
place, a size or a text. A trace keeps its colour in every scheme of a mode. A choice shows at the
next picture. The choices are the instrument's preferences: the settings file keeps them by name, a
settings file that names no look gets the factory look, and setups and Default Setup leave them alone.
Factory reset puts the factory look back.

A selected item is painted by its scheme: Leaf fills it and draws a line above and below, Flint fills
it with a 3-pixel bar in `accent` at its left, Birch and Copper fill a solid block of `accent` with its
text in `accent-ink`, Fjord fills it with rounded corners. Where it is not the block, the fill is `pick-bg`
(edge `pick-edge`) in a pane's table and `on-bg` (edge `on-edge`) in a sheet; the text is `pick-fg`.

Tokens by job:

| Job | Tokens |
|---|---|
| Channels, math, references | `c1`, `c2`, `math`, `ref` (REF B at 9/15 over `plot`), `mask` |
| Plot ground and graticule | `plot`, `grid`, `grid-minor`, `centre`, `ruler`, `axis-c1`, `axis-c2`, `badge-ink` |
| Trigger, and nothing else | `trigger`, `trig-zero`, `trig-level` |
| Selected or being changed, and nothing else | `accent`, `accent-ink`, `pick-bg`, `pick-edge`, `pick-fg`, `on-bg`, `on-edge`, `tab-on` |
| Run state | `run`, `stop` |
| Text | `fg`, `dim` (not in use, still at 4.5:1 contrast) |
| Bars | `lcd-bar`, `lcd-line` (head), `lcd-bar2` (sub-bar), `lcd-foot-line`, `divider` |
| Rail and F-key column | `well`, `rail-line`, `rail-fg`, `slot-empty` |
| Pane, foot jobs | `pane-bg`, `pane-line`, `tool-key`, `tool-fg` |
| Cursors | `cursor`, `cursor-badge`, `cursor-ink` |
| Spectrum marker | `fft-cursor`, `fft-mark-bg` |
| Record bar | `nav-edge`, `nav-handle`, `nav-fill`, `nav-shade` |
| Notes, help | `info-bg`, `info-edge`, `info-fg` |
| Warnings, faults | `warn`, `danger-fg` |
| Super-resolution | `sr` |

---

## 9. Load-bearing constraints (why the design is shaped this way)

1. **The renderer never touches GPMC.** All capture, halt, drain, and re-arm happen on
   the single acquisition owner. The renderer works from a frozen copy only. A second bus
   consumer during the owner's capture-halt window would wedge the engine — the renderer
   must never introduce one.
2. **The display is paced (§2).** The renderer shares the ARM SoC with the acquisition, panel
   and publish goroutines; a loop that draws as fast as it can starves them, and both the
   capture uniformity and the served frame rate suffer.
3. **Draw only `[:Valid]`.** The `C1`/`C2` buffers are sized to the arena's native-fast
   capacity and reused; the tail past `Valid` is stale data from a previous band.
4. **The producer must clear `IsEnv`/`EnvCols` on every real-time frame** (§3). The
   renderer's `IsEnv`-first branch order makes a stale flag render as a solid fill on fast
   bands. This clearing is mandatory on the reused round-robin buffers.
5. **The framebuffer fd is a fresh open, not inherited** (§1.1) — the opposite of the
   GPMC and `/dev/fpga_key` fds.
6. **Never fabricate an edge.** When there is no real crossing (`EdgeX < 0` and no
   fallback crossing), centre on the record middle and show the rail as captured.
7. **Interpolate only real samples.** Linear interpolation is display reconstruction of
   captured samples; it must never invent samples, and sinc/sin(x)/x must not be used
   (it overshoots the band-limited edge).
8. **Draw a full frame before Present.** The back buffer always holds a complete picture
   (§4), which is then flipped whole.
9. **Hold, don't blank, on a quiet display.** `Consume` returning `false` means that the last
   frame stays on the screen; the state text says that it is an earlier one (§7).
10. **Draw through the surface interface (§1.3), not `/dev/fb0` directly.** The renderer
    must be surface-agnostic so an in-memory surface can back it for verification.

---

## 10. The instrument frame

The frame (`open-dso-core/render/shell*.go`) is the whole picture of an 800×480 LCD without touch:
the plot with its bars, panes, sheets and notes. It is drawn from the frozen frame, the display state
and a **view snapshot** (`uimodel/wsview.View`) the panel controller builds: plain data (texts,
semantic colours, layout numbers), no logic. The renderer never reads capture state. What the keys and
knobs do is spec 08 §7.

### 10.0 Text

Text is anti-aliased: a glyph is a box of 4-bit coverage blended over its ground. The glyphs, their
advances and the text cells are generated into `open-dso-core/design/uifont_gen.go` by
`gen_uifont.py`; there is no font file on the instrument.

| Face | Use |
|---|---|
| `Sans12` | labels, body text, captions, help |
| `Sans12B` | the head's texts, F-key names, readings |
| `Sans13B` | the choices of the F-key column |
| `Mono12`, `Mono12B` | table cells and values (digits all as wide) |
| `Sans11` | axis numbers, rail tags, sheet tabs |
| `Sans30B` | the note name of the Sound view |

Every face exists in five typefaces (Standard, Mono, Serif, Condensed, Rounded) with the same runes,
text cells and baselines. The layout is measured in Standard; a text that is wider in another
typeface is set closer, first its spaces and then its letters, so it keeps its place and is never cut
by the choice of typeface.

**Wording and numbers.** A value has a space before its unit (`500 mV/div`, `12.5 kHz`), at most the
digits its resolution gives, and an SI prefix chosen by magnitude, `µ` included; the minus is `−`,
the probe factor `10×`, a difference `Δ`. A value that rounds up to 1000 of a prefix takes the next
one. Channels are `CH1`, `CH2`. Titles are in sentence case. A reading without a value is a dash.

### 10.1 Layout, head and foot

Rows and columns of the frame (constants of `shell.go`):

| Part | Place | Ground, line |
|---|---|---|
| Head | rows 0–23 (24 high) | `lcd-bar`, `lcd-line` |
| Pane | under the head, as high as its rows (§10.3) | `pane-bg`, `pane-line` |
| Sub-bar | 22 high, under the pane | `lcd-bar2`, `pane-line` |
| Plot | what is left | `plot` |
| Record bar | 20 high, over the foot, in SCOPE only | `plot` |
| Foot | rows 456–479 (24 high) | `lcd-bar`, `lcd-foot-line` |
| Rail | 36 wide at the right edge, head to foot | `well`, `rail-line` |
| F-key column | 92 wide at the right edge, in the rail's place | `well`, `rail-line` |

The plot reaches from the left edge to the rail. Its margins on a **Y-T plot** are 1 row above and
below, and at the sides as wide as the axis numbers need: at least 3 pixels, and at least 15 where a
channel's zero badge stands. Every other view has the margins its own numbers need.

In the Y-T plot, from back to front over the graticule and the traces:

- **Trigger:** a vertical line in `trig-zero` at the trigger's time and a dashed line (4 on, 6 off) in
  `trig-level` at its level; a `T` badge of 13 pixels in `trigger` at the plot's top edge over the
  time, and one at the side of the trigger's source channel at the level.
- **Channels:** each channel's volts at the division lines (`axis-c1` at the left, `axis-c2` at the
  right) and its zero as a 13×16 badge in the channel's colour with the channel's digit in `badge-ink`,
  on the same side: CH1 left, CH2 right.
- **Time ruler:** along the plot's bottom, in `ruler`: the times from the trigger in steps of 1, 2, 2.5
  or 5 of a decade, a `0` in `trigger` while the trigger is in view, the unit at the last one.
- **References** dashed (6 on, 4 off) in `ref`; the mask, zones, math and the super-resolution overlay
  in their tokens.
- **Readings** (SCOPE): for each shown channel its name, `Vpp` and frequency in cells that keep their
  place when a figure changes width, with no ground but a rim in the plot's colour. They stand in a
  row no trace runs through: over the ruler, else under the top `T` badge, else in a row of 18 the
  plot gives up. The better row is taken again only after it has been free for 60 pictures.

**Record bar.** SCOPE shows it while the plot holds less than the record: the whole record as a
minimum and maximum per column, the part on the plot in a bracket (`nav-edge`, handles 4×14 in
`nav-handle`, tinted `nav-fill`), the rest shaded with `nav-shade`.

**Head.** From the left: the workspace's name (or the open tab's), a 7-pixel marker (round while
running, square when stopped) and the acquisition state in words:

| State | Text | Colour |
|---|---|---|
| AUTO searching | `Autoset · searching` | `fg` |
| A decoded stream | `Stream · starting`, `Running · stream` | `fg`, `run` |
| Stopped, stopped by a Single | `Stopped`, `Stopped · single` | `stop` |
| Single armed | `Single · waiting` | `fg` |
| Roll | `Running · roll` | `run` |
| No trigger lately, or Normal without one | `Running · waiting` | `fg` |
| Triggered | `Running · triggered` | `run` |
| Auto without a trigger | `Running · auto` | `run` |

The first row that holds is the text. At the right, each in a slot of a fixed width so that no figure
moves its neighbour, read from the right edge: the sample rate (`/ch` when several channels are
sampled), the time/div the plot shows, the trigger, and the frequency of the trigger's channel
(not in SCOPE, whose readings have it, nor in Sound). The
trigger is, in `trigger`, its source, a slope arrow and the level; a trigger that is no plain edge is
named in words (`SPI · 55 AA`, `CH2 pulse < 5 ns`, `CH1 zone`, `CH1 video line 20`). Columns 240–440 hold
the instrument's address, dimmed, and while a record or image loads its percentage and progress bar.

**Foot.** From the left, each channel's scale, coupling and probe (`CH1 500 mV/div · DC · 10×`, or
`Off`); the jobs of the knobs (the control in bold `tool-key`, its job in `tool-fg`, a push marked `⤓`);
what the workspace's key does again (`F2 again · Choose a view`); the trigger mode (Auto, Normal,
Single); the record's depth. When it is too long the depth goes first, then the words of the scales.

**Rail.** One row a key, the rows' centres at the keys' (80, 160, 240, 320, 410): `F1` in `Sans12B` over
the workspace's tag (Scope, Bus, FFT, Meas, Comp) in `Sans11`; the active one filled: solid
`accent` in Leaf, Birch and Copper, `on-bg` in Flint (with a 3-pixel bar in `accent` under the tag) and in
Fjord (with rounded corners).

### 10.2 Cursors

A pair of time cursors (vertical) or volts cursors (horizontal), off by default (the CURS tab,
or the Adjust push in MEASURE). They are anchored to the signal, not the screen: a time cursor
keeps its time from the trigger (seconds), a volts cursor its volts at the probe tip of the
channel it was placed on (the trigger source for "At trigger" and AUTO, else the shown channel).
A timebase, trigger position, zoom, V/div, offset or probe change moves them on the screen to
the same instants and levels, so `Δt` and `ΔV` read as before. The settings file keeps them the same
way: `cur_t`, `cur_v`, the channel `cur_v_ch`, and `cur_at`, which says that they are placed.

The panel hands the renderer their screen fractions (beyond 0..1 when off the screen). Each is a line
in `cursor`, 4 pixels on and 4 off, across the plot, drawn after everything else in it and leaving
out the dashes that would cross a text. Its letter stands in a 17×17 badge (`cursor-badge`, ink
`cursor-ink`) at the plot's edge; the one Adjust moves has a ring in `accent`. A cursor off the screen
keeps its value and shows as an arrow with its letter at the side it is beyond.

A single slow detent of Adjust (150 ms or more after the last) moves a cursor a thousandth of the
screen, a quick turn a hundredth a detent; an off-screen cursor comes in from its edge. The CURS rows
give the time or volts and where the cursor shows.

The read-out stands in the readings' row at the right: `Δt` and `1/Δt` for time cursors (a dash for
`1/Δt` when `Δt` is zero), `ΔV` of each shown channel for volts cursors. MEASURE's pane lists each
cursor's time from the trigger, read through the trace window (§4.1), and the shown channels' trace
volts there.

### 10.3 Task workspaces

| Workspace | Pane | Plot |
|---|---|---|
| SCOPE | none | the Y-T plot, or X-Y |
| BUS | the packets, 2 to 5 rows by the length of the list; the eye's figures; one line for the stream; none for Visual | the Y-T plot with the decode strip, the eye diagram, the stream's transcript, or the picture of the bus |
| SPECTRUM | the peaks, 3 to 5 rows, beside a small time trace; Sound's own pane | FFT, waterfall, Bode or sound |
| MEASURE | the statistics, 3 to 5 rows, or all values, 9 rows | the Y-T plot with the cursors |
| COMPARE | five rows | the Y-T plot with references, mask and math |

A table of `n` rows is `8 + 17·(n+1)` pixels high (a row is 17, one is the heading). A pane grows at
once and shrinks only after its smaller size has served for 60 pictures, so the plot does not jump
with the traffic. The eight divisions always span the plot.

**Sub-bar.** The view's title at the left (`Packets`, `Eye diagram`, `Stream`, `Visual`, `Waterfall`, `Bode`,
`Sound`), its caption, status or notice in the middle, the span or the pane's own word at the right. It
is left out where the pane's table says the same (BUS packets, the peak table, MEASURE, COMPARE) and in
SCOPE; a warning or a notice then goes into the plot's readings row.

- **BUS packets:** a table of Packet, Start, Hex, Text and Status in columns that hold still while the
  same messages repeat, the selected packet painted as selected, a packet with a decode error marked
  in Status; beside it a column of 225 pixels with the facts of the bus and of the selected packet
  (lines, rate, format, address, start, match). Zoomed, the packet's interval is tinted on the plot.
- **Byte picker:** a pane 64 pixels high in the table's place: the bytes in cells of 32 pixels, the
  picked ones painted as selected, their number changed with F2 and F3 (spec 08 §7.2).
- **Eye diagram:** the plot shows two UI around the bit centre (192 grid columns per UI, 2 px each,
  768 px), the 8 divisions in 2-px rows; the fold's density in four shades mixed from the data line's
  channel colour over `plot`; the eye opening as a dashed box, `Opening`; the sample-point (`S`) and
  threshold (`T`) cursors with their badges. The pane has the figures (bit rate, UI with its samples
  per UI, crossing, UI folded, eye height and width, rise, fall, TIE rms and pk-pk, RJ / DJ, period and
  cycle-to-cycle jitter) with `<`/`>` on bounds when the edges fall between samples, and a warning
  when sample-limited. The eye folds full-rate raw records only (`Frame.FullRate`: the converters' own
  samples, no envelope, decimation, roll, average, ERES or precision filter; it leases them while shown
  and between captures; leaving the eye, by another view or another workspace, ends that lease, and a
  raw read in flight only for it is abandoned, so the packets come from the live capture at once), every
  sample of a fast bus; any other frame leaves the eye as it is, so it never flips to a coarser picture
  between them. Without a full-rate frame it says why (`Waiting for a full-rate capture...`, or the S/DIV
  or ACQ setting that gives one), and an eye that has gone 6 s without one while running is marked
  `Held: no full-rate capture for N s`. It starts over when its settings change, or when three captures
  in a row are off its clock period. The web's eye draws the same picture with the same figures in the
  same order (one engine: the JS eye and its Go port agree step for step).
- **Stream:** the pane is one line of 26 pixels, the stream's state and what stops it; the plot shows
  the transcript, up to 24 lines of 14 pixels in the mono face, or the record of a stopped stream.
- **Visual:** the picture of the bus's traffic for the protocol decoded.
- **FFT:** 9 divisions of 10 dB, the top one 10 dB above the peak, frequencies in steps of 1, 2 or 5; the
  marker is a line in `fft-cursor` with its figures in a pill on `fft-mark-bg`. The pane has the peak
  table (frequency, level, level against the largest peak, harmonic), THD, the window and its
  resolution bandwidth.
- **Waterfall:** a row for each 2048-point stretch of a capture whose spectrum has 4096 points or more
  (the stretch at the spectrum's stride and span, the newest on top), else the spectrum as one row; its
  caption gives the rows' resolution too. On the bench at 5 us/div it fills its 432 rows in about 20 s
  at 5 frames a second.
- **Bode:** gain in the upper 56 % of the plot, phase below, over a logarithmic frequency axis.
- **Sound:** the note or the meter in the pane, its trace below.
- **MEASURE:** the statistics table (Source, Now, Mean, Min, Max, σ, N), or all values in two halves of
  nine (the 18 parameters, preshoot included, in the web's names and order), and the cursors' facts.
  The statistics count only while MEASURE is shown, as on the web. On a live min/max frame, rise, fall
  and over/preshoot come from the frame's full-rate edge windows (`Frame.Edge`, `EdgeOpp`: 1024 record
  words around the trigger edge and around the next edge the other way), and so do the timing and the
  mean of a signal the envelope does not resolve (`WindowTiming`, `WindowMean`); the other figures come
  from the envelope; an inverted channel is inverted after both. The windows are read twice a second
  and carried to the frames between (`Frame.EdgeRead` numbers the reads): the statistics count a window
  figure on the frame its read is new to, each other figure once a frame.
- **COMPARE:** the rows Master, REF A, REF B, Mask and Math under Input, State, Detail and the Adjust
  push's action; a master under way shows a 120-pixel progress bar.

**Focus view.** The Display key gives a Y-T plot the whole 800×480 without margins, bars, pane or rail.
One line at the top left has the state, each shown channel's scale and frequency and the time/div; at
the top right stands the key that brings the frame back. The badges stand inside the plot.

### 10.4 Settings sheets, reviews and the F-key column

A sheet, a review and the match editor fill the frame between head and foot; the trace goes on in the
preview only.

**Sheet.** A **tab strip** of 29 pixels under the head, the workspace's own tabs first, the open one
painted `tab-on`. The rest, left of the F-key column, is two columns, the left one 11/21 of the inner
width:

- **Left, the rows,** 34 pixels each: the label at the left, the value now in `Mono12B` at the right, a
  number also with a gauge of its range. The highlighted row is painted as selected. A row under edit has
  its value in a box in `accent`; a number edited digit by digit has the digit underlined. A row the
  other settings leave without use is dimmed. "More above" and "more below" say that the tab goes on.
  Under the rows stand up to three lines of the tab's live status.
- **Right, the preview** (`Signal preview`): the live trace with the trigger's time and level, or the
  X-Y, FFT or Bode view being shown; under it the **help box** (`info-bg`, a 2-pixel edge in `info-edge`):
  what the row does, its range and what it needs. On the Help page the guide takes the place of both.

The foot's row (ground `lcd-bar2`, line `tool-line`) names the controls that work here instead: Adjust
for the row and its push for the edit, Position to change the row, S/DIV for the tab, F1–F5 for the
choices, Menu to close.

**F-key column.** 92 pixels wide, shown while a sheet, a review, the match editor, the byte picker or
the view list is open: on each key's row its name, its choice in `Sans13B` (on two lines when it is
long) and a small value under it. The choice in force is painted as selected; the name of its key is in
`accent`. A key without a choice has its name in `slot-empty`.

**Byte picker on the BUS tab:** its bytes take the preview's place. **Match editor:** a title, the
pattern with its insertion cursor and the count of its units (32 at most), and the grid of the key set
shown, left of the F-key column.

**Review.** The resource and the facts it would replace as rows, the preview, and in the help box the
consequence. F1 is Cancel; F5 is the action, dimmed until the key that opened the review is released.

### 10.5 Notes and the screen saver

**Notes.** A note never sits on something to be read. A short notice stands in the sub-bar or in the
plot's readings row; a longer one, of 6 lines at most, in a box over the traces under the `T` badge
(`info-bg`, `info-edge`, at most 560 wide). Over a view that fills the plot with its own texts it gets a
strip above the foot with lines of 16, the view laid out above it; under a sheet it takes the hints'
row for its time. Work with a
known length has a progress bar of 6 pixels with it. A remote's change is one such line for 1.5 s. After
a workspace key its name and what the key does again stand beside the key for 1.6 s. All durations run
on the panel controller's clock.

**Screen saver.** After the SYS tab's Screen saver time without input (spec 08 §7.5) the loop stops
drawing the workspace and draws only the saver: the screen black, a 240×144 mini view of the live frame
(graticule, traces, trigger pointer), and under it the run state (`RUN`, `STREAM`, `STOP`, `SINGLE`), the
time/div, and a running mask test's `MASK pass N  FAIL M` or `Any key wakes the screen`. Under a light
skin it is drawn in the Night colours. The box, 36 rows higher than the view, moves one pixel right or
left and one up or down every 200 ms, bouncing off the edges (`SaverPos`), so no pixel holds one image
and the path repeats only after hours; the loop repaints at that step, not every tick. After the Screen
off time it presents one black frame and drives gpio7 low (spec 08 §10.1); on the next input it repaints
the workspace in full and then drives gpio7 high. While the screen sleeps the loop still runs the panes'
analysis, the waterfall's rows and the lamps; only the render stops. `/api/screen.png` and the hardcopy
always render the workspace.

### 10.6 Cost

The heavy analysis (decode, the eye fold, the spectrum, the measurements, the repeat test) runs once per
published frame in the panel's `OnFrame`, called by the display loop before it builds the view; the
renderer only draws. The repaint signature includes a fingerprint of the view, so a held display is
redrawn exactly when something on it changed.

### 10.7 Second-channel envelope

The slow/roll picture is a **per-channel** min/max envelope: each shown channel in its own colour,
built from its own samples and drawn with the per-column min..max fill of §6.3. The min/max reduction
is stored **planar, channel-major**: `channels × EnvCols` entries, channel `ch` occupying
`EnvMin[ch·EnvCols : (ch+1)·EnvCols]` (same for `EnvMax`). The producer reduces C1 into the first planar
part and, when two channels are enabled, C2's drained window (the roll producer already captures C2 into
its own ring) into the second. No capture or bus access is added: C2's samples are drained alongside
C1's.

### 10.8 Backlight

**Brightness/dimming** has no firmware-controlled path; the panel runs at a fixed/full backlight, and
the GPIO enable line is a binary on/off with no brightness register. The kernel's `tlc59108-bl`
backlight device does not dim this panel (spec 08 §10.1). The framebuffer bring-up (driver load order,
GPIO7 enable, `mmap`) is fully specified in §1.4.
