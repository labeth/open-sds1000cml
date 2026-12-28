# 10 — Calibration

> **Implementation status:** the clean-room app parses every section, each only with its guard
> present (§2.1, §3.2), and applies:
>
> - **Block A**: gain DAC, offset zero, the DC diagnostic (§3, §7).
> - **Digital gain trims**: each channel's volts on its range are multiplied by its trim (the factory
>   FPGA multiplies the codes; the open FPGA has no gain register, so the trim is in the trace's
>   scale, the web page's and SCPI's volts and the trigger marker). On the reference unit they cut
>   the amplitude spread across 50–200 mV/div from 6–11 % to about 1 %.
> - **Block B**: each channel's trigger-level slope is 25 × its mean gain codes a volt and its 0 V
>   code its mean zero less 439.4, the shift between the factory app's zero and this comparator's
>   measured on the reference unit (the slope agreed within 0.2 %). A file more than 100 codes or
>   8 % from the measured fit `31437 − 911·V` (§7.5) is not taken.
> - **Serial number**: `*IDN?` and the identity.
>
> Not applied: the **ADC lane offsets** (the app measures the cores' offsets and gains live from
> its own records (spec 03), and the factory FPGA's ten lanes do not map onto the open FPGA's cores), the **EXT
> trigger** calibration (no external trigger source is offered), the **pipeline delay and
> horizontal tables** (the factory app measures them for its own FPGA, whose ID the file records,
> and the open FPGA has its own pipeline) and the **bandwidth-option code** (its derivation is not
> known).

Per-unit analog calibration: the on-flash `calibration.dat` blob, its on-disk
envelope (checksum + scramble), its record layout, and how those records are
unpacked into the in-RAM cal table that the vertical (gain/offset) and trigger
(level) paths consume. This spec covers the load path (file → RAM), the table
geometry, the compiled-default fallback, and the volts↔code formulae that turn a
cal record plus a user setting into the exact byte written to a DAC.

The calibration data is **per-unit**: the numeric gain/offset constants live only
on the unit's flash, not in the firmware image. The firmware supplies the
**envelope, layout, and formulae** (all documented here); it reads the **values**
at boot.

---

## 1. Storage

Calibration lives on the factory volume `firmdata0` (UBI volume `ubi2_0`, mounted
`ro,sync` ubifs at `/usr/bin/siglent/firmdata0/`).

| File | Purpose | Size |
|------|---------|------|
| `calibration.dat` | active per-unit calibration blob | 2752 B (`0xac0`) |
| `calibration_bak.dat` | redundant backup (identical format) | 2752 B |
| `bandwidth.txt` | bandwidth-option/limit setting | text |
| `bw_flag.dat` | bandwidth-flag state | — |

**Requirements**

- Read `calibration.dat` at boot. On any validation failure fall back to
  `calibration_bak.dat`. If both fail, keep the compiled defaults (§6) running.
  The backup step is this app's choice: the factory app reads only
  `calibration.dat` at boot and uses `calibration_bak.dat` only when it copies or
  restores the file (§5).
- `firmdata0` is mounted **read-only**. Never write the live volume during normal
  operation. To pull the file for a read-only clone:
  `mount -o ro,sync -t ubifs ubi2_0 /mnt/firmdata0` and copy it off.
- `cali.bin` (on the `usr/` volume) is a **separate** transport/backup envelope
  wrapping a gzip-tar — it is **not** the live cal blob. Do not confuse the two:
  different volume, different writer, different format. To read it standalone,
  skip its `0x98`-byte header and `tar zxf` the remainder.

---

## 2. On-disk envelope

`calibration.dat` is 2752 (`0xac0`) bytes. Word-0 is a checksum target; the rest
is a scrambled payload.

```
+0x000  u32 (LE)  checksum target      (two's-complement additive checksum of the payload)
+0x004  0xabc B   scrambled payload    (2748 bytes: guarded sections, §3.2)
```

All offsets in this spec are **de-scrambled payload offsets** (file offset − 4)
unless marked as file offsets.

### 2.1 Acceptance: checksum, then a guard per section

Two's-complement additive checksum over the payload byte span:

```
sum   = Σ payload bytes            (uint32, mod 2^32)
valid ⇔ ((~sum) + 1) == word0      (equivalently (sum + word0) == 0 mod 2^32)
```

- Span: the full `0xabc` (2748) payload bytes, starting at file `+0x04`.
- Target: word-0 of the file (per-unit data, **not** a firmware constant).

**The checksum gates the whole file.** On mismatch, or a missing file, the
factory app silently keeps its boot values (§5): it shows no message and does not
try `calibration_bak.dat`. The *"Calibration data is not compatible!"* string in
the firmware is never referenced, and *"Calibration memory lost"* is only an
entry in the SCPI error-string table.

**Each section then has its own guard.** After de-scrambling, the factory app
applies each section of §3.2 only if the guard word that follows it equals the
present-magic `0x0000dcba` (one section instead needs the word `0x12345678`).
A section whose guard is missing is skipped silently and its RAM keeps the boot
values; the other sections still load. A file that holds only the Block A
records, with every other byte zero, passes the checksum and loads **nothing**.
Whoever writes a file for the factory app must keep every guard: change the
records inside an existing file, then recompute word-0.

This app reads only Block A and accepts on the checksum alone (§5); a unit's own
file always carries its guards.

The bandwidth-option code at the end of the payload has a second checksum and a
`0x18` guard of its own, checked only by the bandwidth-option path (§3.2).

### 2.2 Scramble

The payload (`0xabc` bytes) is de-scrambled by three byte-involutions applied
**in this order**:

1. **Reverse** the whole `0xabc`-byte buffer.
2. **NOT the entire back half:** for `i` in `[len - len/2, len)`, `buf[i] = ~buf[i]`
   (bitwise NOT of every byte in the back half).
3. **NOT every byte at a triangular index:** walk positions `1, 3, 6, 10, 15, …`
   (start at index 1, add an incrementing step each hop) and bitwise-NOT each byte
   in place, while `pos < len`. Index 0 is excluded.

This produces the `0xff…` runs visible in the raw file. **The transform is NOT
self-inverse** — applying it twice is not the identity. To **write** a cal file,
apply the inverse (the same three involutions in **reverse** order: NOT-triangular,
NOT-back-half, reverse), then recompute the word-0 checksum over the scrambled
payload.

After de-scramble, the 2748-byte payload holds the cal records (§3).

---

## 3. File record layout

The cal records are packed at **de-scrambled payload byte 0**, stride **8 bytes**,
24 records (2 channels × 12 V/div decades). Channel ordering is CH0 records
`[vd 0..11]` immediately followed by CH1 records `[vd 0..11]`.

| Field within record | type | meaning |
|---------------------|------|---------|
| `+0` | i16 | GAIN-DAC code (fine analog gain) |
| `+2` | i16 | OFFSET-zero code |
| `+4` | f32 | GAIN coefficient (per-decade) |

**Record base (de-scrambled payload byte offset):**

```
base(ch, vd) = (ch*12 + vd) * 8          // ch ∈ {0,1}, vd ∈ {0..11}
GAIN-DAC = i16 @ base+0
OFFSET   = i16 @ base+2
GAIN     = f32 @ base+4
```

**Worked offsets** (verifiable on a fresh build):
- CH0 vd0 → payload byte `0`.
- CH0 vd11 → payload byte `88` (`0x58`).
- CH1 vd0 → payload byte `96` (`0x60`).
- CH1 vd11 → payload byte `184` (`0xb8`).

There are **12 fully-populated per-V/div records per channel** — no PGA-stage
sub-table, no interpolation, no expansion. Do not attempt to reconstruct extra
stages.

**Two per-tier vertical offset-zeros.** The per-V/div `OFFSET-zero` code changes
only across the coarse-attenuator boundary, so each channel effectively carries
**two** offset-zeros: one for the **×1 sensitive tier** (V/div ≤ 200 mV, records
idx 0–6, coarse relay bit 2 = 0) and one for the **×25 attenuated tier** (V/div ≥
500 mV, records idx 7–11, bit 2 = 1). Centring a channel uses the offset-zero of
the tier the active V/div falls in (≈10445 at 1 V/div in the attenuated tier;
boot default `0x27ef` = 10223). Do not centre across both tiers with one code —
the two tiers have distinct zeros.

Two per-tier calibration constants govern the **single** offset DAC (there is no
second offset actuator): the per-tier offset-zero, which is the DAC's centre code,
and the per-tier analog gain, which sets how far the injected offset moves the
trace. The per-V/div GAIN coefficient (`+0x04`) tracks that analog gain and is
proportional to V/div within a tier. Because the analog gain scales the offset by
V/div, the offset code runs at a **fixed codes-per-volt within each tier** (≈100
codes/V attenuated, ≈4392 codes/V sensitive), not scaled by V/div (§7.4).

### 3.1 Block B: trigger-level calibration

Block B (payload `0x5c4`–`0x683`) has the same geometry as Block A: 24 records,
stride 8, CH1 `[vd 0..11]` then CH2. It calibrates the **trigger-level DAC**, not
the vertical path:

| Field within record | type | → RAM (§4.1) | meaning |
|---------------------|------|--------------|---------|
| `+0` | u16 | `+0x10` | trigger-level zero code |
| `+2` | u16 | (`+0x12`, never) | alternate offset-zero, see below |
| `+4` | f32 | `+0x0c` | trigger-level gain (≈35–41 on a representative unit) |

The factory app sets both trigger-level DAC lanes (§7.5) to
`code = zero + level · gain / scale(ch, vd) + 0.5`, adding `31 · gain` in two of
the trigger-coupling modes.

The 16 bytes after Block B (payload `0x684`–`0x693`) calibrate the external
trigger input the same way: f32 gain at `+0` and u16 zero at `+0xa` for EXT, f32
gain at `+4` and u16 zero at `+0xc` for EXT/5. AC-line trigger uses a fixed code.

**The `+2` word is never loaded.** The writer stores RAM `+0x12` there, and the
loader means to load it back when it lies in `(0x7d64, 0x7e09]`, but its two
range tests are inverted and can never both pass. So after every load
`+0x12 == +0x08`, which is what this app does (§4.2). Real units hold values
inside that window.

### 3.2 Payload map

Every section is followed by its guard word (`0x0000dcba` unless noted). A
section is applied only when its guard is present (§2.1).

| payload | size | contents | guard |
|---|---|---|---|
| `0x000`–`0x0bf` | 0xc0 | Block A: gain DAC, offset zero, gain per channel and V/div (§3) | `0x5c0` |
| `0x0c0`–`0x33f` | 0x280 | ADC lane offsets: 2 ch × 8 offset positions × 10 lanes × i32, each lane minus lane 0 | `0x5c0` |
| `0x340`–`0x5bf` | 0x280 | unused, zero | — |
| `0x5c4`–`0x683` | 0xc0 | Block B: trigger-level calibration (§3.1) | `0x694` |
| `0x684`–`0x693` | 0x10 | EXT and EXT/5 trigger-level calibration (§3.1) | `0x694` |
| `0x698`–`0x6f7` | 0x60 | digital gain trim: 2 ch × 12 V/div × f32, nominal 1.0 (§4.3) | `0x6f8` |
| `0x6fc`–`0x75b` | 0x60 | sample-pipeline delay for the 8 fastest timebases: 8 × {i32 A, i32 B, i32 C} | `0x75c` |
| `0x760`–`0x96f` | 0x210 | horizontal position calibration: 2 tables (interleaved and normal mode) × 33 timebases × {i32 a, i32 b} | `0x970` |
| `0x974` | 4 | word `0x12345678`, required for the next two tables | — |
| `0x978` | 4 | snapshot of an FPGA ID register (low byte) | — |
| `0x97c`–`0xa83` | 0x108 | horizontal delay: 2 acquisition modes × 33 timebases × i32 | `0x974` word |
| `0xa84`–`0xa8b` | 8 | factory-mode flag: one of two 8-byte keys | — |
| `0xa8c`–`0xa9f` | 0x14 | serial number, 18-byte string + 2 pad bytes | `0xaa0` |
| `0xaa4` | 4 | checksum over `0xaa8`–`0xabb` | — |
| `0xaa8` | 4 | guard `0x18` | — |
| `0xaac`–`0xabb` | 0x10 | bandwidth-option code (16 ASCII characters) | `0xaa8` |

**What the sections drive in the factory app:**

- **ADC lane offsets** are written as 40 FPGA registers whenever the timebase or
  channel set changes, from the table of the active channel. At slow timebases,
  and when both channels are on, every register group gets the middle offset
  row. Self Cal measures them first, at 8 offset-DAC positions.
- **Digital gain trims** go to an FPGA gain register per channel (§4.3). Factory
  Self Cal steps each trim by ±0.01 within 0.7–1.3; SCPI `VADJ` sets one.
- **Pipeline delay** `C` shifts the trigger/record position conversion at the
  fastest timebases; `A` is a per-timebase adjust limit and default; `B` has no
  reader.
- **Horizontal position and delay tables** are added to the horizontal position
  correction per timebase and acquisition mode. SCPI `AHAD` and `HADJ` fill the
  first; the second is measured automatically in factory mode when the FPGA ID
  register changes.
- **Serial number** feeds `*IDN?` and the serial-number query.
- **Bandwidth-option code** is checked only on later hardware revisions. It is
  matched against codes derived from the serial and model for 40, 70, 100 and
  150 MHz, and sets the model's bandwidth limit. It encodes bandwidth only.
- **Factory-mode flag** enables writing the Self Cal results and the factory
  adjust pages back to this file. On customer units it holds the "off" key.

**Persistence.** User Self Cal measures the ADC lane offsets and the offset zeros
`+0x08`/`+0x12` (and, in factory mode, the gain DAC and digital gain trims) into
RAM only. It writes `calibration.dat` only in factory mode, so on a customer
unit the result is lost at reboot. Each write of a section re-reads the file,
replaces that section, stamps its guard, re-scrambles and recomputes word-0.
Self Cal does not store calibration in `setup/startup_set.dat`: that file holds
front-panel state only (word-0 is its own checksum, `V1.3` at `+4`).

---

## 4. In-RAM cal table

The unpacked records are overlaid onto the live cal table in `.data` at base
**`0x32ced8`**, one contiguous block per channel:

| Item | Value |
|------|-------|
| table base | `0x32ced8` |
| per-channel block | `0xf0` = 240 B (CH0 @`0x32ced8`, CH1 @`0x32cfc8`) |
| per-V/div record | `0x14` = 20 B, 12 records per channel |
| record address | `rec = 0x32ced8 + ch*0xf0 + vd*0x14` |

### 4.1 Record fields (20 bytes)

| off | type | field | meaning |
|-----|------|-------|---------|
| `+0x00` | i16 | GAIN-DAC code | fine analog gain, written to the gain DAC (§7.2) |
| `+0x04` | f32 | GAIN | per-decade gain coefficient (`codes/volt = analogVdivK/GAIN`); the factory app also scales the offset-DAC position by it — **not** the render vertical-gain path (§7.1) |
| `+0x08` | i16 | OFFSET-zero code | boot default `0x27ef` = 10223 |
| `+0x0c` | f32 | trigger-level gain | from Block B (§3.1) |
| `+0x10` | u16 | trigger-level zero | from Block B (§3.1) |
| `+0x12` | i16 | alternate offset-zero | used instead of `+0x08` in one two-state channel setting; equal to `+0x08` after every load |

### 4.2 FILE → RAM mapping

| RAM field | ← file | note |
|-----------|--------|------|
| `+0x00` GAIN-DAC | record `+0` | |
| `+0x04` GAIN | record `+4` | |
| `+0x08` OFFSET-zero | record `+2` | |
| `+0x12` live-zero | record `+2` | **unconditional copy of `+0x08`** — no branch |

**Traps.**
- `+0x12` is always a direct copy of `+0x08`. There is **no** conditional
  overlay from a second block; on a representative unit `+0x12 == +0x08` and the
  loader never reads any other value into it.
- The RAM record fields at `+0x0c` and `+0x10` are the trigger-level
  calibration from Block B (§3.1). The factory app loads them; this app does
  not, and sets the trigger level by its own map (§7.5).

### 4.3 Auxiliary scale table (no-op)

A parallel f32 table at `0x32d7ec` (per channel × V/div) is rebuilt at run time
as the file's digital gain trim (§3.2, nominal 1.0) times a per-channel factor
kept with the front-panel settings. Its entry for the active V/div is written to
an FPGA gain register per channel as Q8 (`trim · 256 + 0.5`, 10 bits). It is
also a divisor in the offset and trigger-level formulas when a per-channel mode
flag is set. These trims are small (0.95–1.05 on a representative unit); the
per-detent vertical gain itself is done in hardware (the gain DAC), and the
render applies a **constant** scale (§7.1), never the `+0x04` GAIN coefficient. A `+0.5` round bias (`0x3f000000`) is added
when computing an integer DAC code from a float.

---

## 5. Load path

**Factory app.** The table at `0x32ced8` starts out holding the app's
initialised data, which are its boot defaults (§6). At boot it reads
`calibration.dat`; on a checksum pass it de-scrambles the payload and applies
each section whose guard is present (§2.1, §3.2). On a checksum failure or a
missing file it keeps the boot defaults without a message, and it never reads
`calibration_bak.dat` at boot. The backup is written by copying a checksum-valid
`calibration.dat`, and restored only by a factory action.

**This app:**

1. Start from the compiled defaults (§6).
2. Read `calibration.dat`; compute the word-0 checksum over its 2748 payload
   bytes (§2.1).
3. On checksum **PASS**, de-scramble and overlay the Block A records (§4.2).
4. On checksum **FAIL**, retry the whole step with `calibration_bak.dat`.
5. On both **FAIL**, keep the compiled defaults and log *"Calibration memory
   lost"*.

This app does not check the section guards: it applies only Block A, and a
unit's own file always carries them.

The formulae (§7) are static firmware; only the record **values** come from the
file.

---

## 6. Compiled-default fallback

When no valid cal file is present, this app seeds every record with generic
constants. They are the factory app's reset ladder, which it applies only from a
factory key sequence or the SCPI `INIT_ADJ` command; the factory app's own boot
defaults are its initialised data at `0x32ced8`, which differ (for example CH1
V/div 0 there holds gain DAC 22502, gain 0.3389, zero 10223, trigger gain 37.0).
CH0
and CH1 share the same default ladder **shape**; CH1 carries small per-channel
trims (below). For each of the 12 V/div records per channel:

- **`+0x08` and `+0x12` OFFSET-zero code** — `0x27ef` = 10223 (write to both;
  `+0x12` mirrors `+0x08` via a `r[9] ← r[4]` copy loop).
- **`+0x00` GAIN-DAC code** — one per decade, seeded by the boot default loader:
  `0xe6, 0xa8, 0x94, 0x5e, 0x45, 0x20, 0x10, 0x08, 0x0d, 0x1c, 0x48, 0x05`
  (`230, 168, 148, 94, 69, 32, 16, 8, 13, 28, 72, 5`).
- **`+0x04` GAIN f32** — one per decade, read verbatim from the firmware literal
  pool @`0x1b208c…0x1b20cc`. The boot default loader seeds **both channels from
  this same 12-value ladder**, so the compiled-default CH1 is identical to CH0:
  CH0 = CH1 = `19.190, 8.845, 3.801, 1.841, 0.936, 16.495, 8.547, 4.206, 1.719,
  0.902, 0.426, 0.169` (endpoints `0x41998553` … `0x3e2d844d`; note the
  `0.936→16.495` per-range break at index 4→5 — a monotonic interpolation between
  the two pinned endpoints is **wrong**, it drops the break; the interior hex
  encodings are not independently pinned).
  **Open:** a real per-unit cal file carries a distinct CH1 sibling set with small
  per-decade trims (representative values near their CH0 siblings: `0.9364, 8.347,
  4.306, 0.852, 0.168`); the full 12 CH1 per-unit literals are not enumerated here
  and are per-unit file data, not compiled defaults.

These are **generic** firmware defaults, not any specific unit's calibration, and
give a working-but-uncalibrated scope until the cal file overlays real per-unit
values. A real unit's gain ladder differs and carries a per-range break — e.g.
CH0 `0.176, 0.439, 0.878, 1.757, 4.392, 8.784, 17.568, 0.977, 1.954, 3.907,
9.768, 19.536` with GAIN-DAC codes `219, 164, 146, 63, 25, 12, 6, 115, 57, 28,
11, 6`.

> **Note.** The `+0x00` GAIN-DAC codes above are firmware constants seeded by the
> boot default loader — not per-unit data. A clone may instead drive the
> per-detent codes from its own V/div ladder (§7.2/§7.3/§7.6); either source
> yields a working-but-uncalibrated front end until the cal file overlays real
> per-unit GAIN-DAC codes into `+0x00`.

---

## 7. Runtime consumption

The cal record feeds three DAC paths. Two vertical DACs (gain, offset) — the
fine-gain DAC on the SPI plane and the offset DAC on the CS3 config plane; the
trigger level DAC is also on the CS3 config plane. **None of these paths ever
writes the FPGA config port `0x2010000e`** — that is the only register that
reconfigures the FPGA, and it must never be written at runtime.

### 7.1 Display scale (code → volts)

The render vertical scale is **25 codes/div**: a calibrated
1-division signal occupies exactly 25 on-screen codes about screen centre.
(The offset DAC and trigger-level DAC run at their own resolutions, distinct
from this display grid — the offset DAC at a fixed codes-per-volt per tier
(§7.4), the trigger-level DAC per §7.5.)

Per-detent vertical gain is done in **HARDWARE** — the fine-gain DAC (record
`+0x00`, §7.2) plus the coarse-range relay (§7.3) — so a 1-division signal always
occupies the same raw codes/div regardless of V/div. The render therefore applies
a **constant** scale, not a per-detent one; this matches the boot firmware's own
auxiliary scale table (`0x32d7ec`, §4.3) being all `1.0`. Two regimes:

- **Analog regime** (cal present, real front-end driving the channel): the HW
  gain DAC has already normalised the detent, so the render passes codes straight
  through with the constant `analogRenderScale = 1.0`:
  `displayed = (code − 128)·1.0 + 128`.
- **Digital-zoom regime** (no cal / no relay, e.g. the bench harness): analog gain
  is fixed at the reference detent `vdivRef = 0.5 V/div` and V/div is a pure
  digital magnification about centre 128: `g = vdivRef / V`,
  `displayed = (code − 128)·g + 128`.

The `+0x04` GAIN coefficient is **not** the render vertical-gain term (applying it
per V/div double-scales: because the cal GAIN tracks V/div within a coarse range,
`GAIN/Vdiv` cancels and adjacent detents render at identical amplitude) and is
**not** the offset-DAC slope. Its only runtime consumer is a diagnostic — the
channel's true DC in volts:

```
analogVdivK = 110.0
dcVolts = (meanCode − 128) · GainCoeff(ch, vd) / analogVdivK
```

which is detent-invariant (`codes_per_volt = analogVdivK / GAIN`, so higher-gain
detents produce proportionally more codes per volt). `analogVdivK` is a
volts-diagnostic constant only; it is **not** in the render/display path.

### 7.2 Fine analog gain DAC (`/dev/spidev1.1`)

The per-detent fine analog gain uses record `+0x00` (GAIN-DAC code):

- **Device:** `/dev/spidev1.1`, opened **mode 3, 8-bit, 300 kHz**, MSB-first.
  (A second fd on the same node — mode 0, 24 MHz — is the bitstream-load fd; never
  use it for gain.)
- **Write:** store the 8-bit code into a 2-byte shadow (`buf[0]` = CH1,
  `buf[1]` = CH2), then emit **two consecutive single-byte `SPI_IOC_MESSAGE(1)`
  transfers: CH2 byte first, then CH1 byte**. No address/command byte; each
  transfer is `len=1, bits=8`.
- **Discipline:** re-emit **both** bytes on every change (an unseeded 0 for the
  other channel would collapse its gain). Seed both channels' shadows to the boot
  detent at open without emitting.

### 7.3 Coarse analog range (`/dev/spidev1.0`)

The coarse range doubles the analog ladder: relay-word `byte[ch] bit2`. bit2
rides the **full 24-bit relay word**, which must be rebuilt in full on every
detent change.

- **Device:** `/dev/spidev1.0`, opened **mode 3 (CPOL=1/CPHA=1), 24-bit,
  300 kHz**, MSB-first (`SPI_IOC_WR_MODE`=3, `SPI_IOC_WR_BITS_PER_WORD`=`0x18`,
  `SPI_IOC_WR_MAX_SPEED_HZ`=`0x493e0`). This is the relay carrier, distinct from
  the gain-DAC/bitstream node `/dev/spidev1.1`; it never touches the FPGA config
  port. Emit as a single 4-byte `SPI_IOC_MESSAGE(1)` transfer (`len=4`, `bits=24`).
- **Word (24-bit, little-endian):** `byte0 = CH1 control`, `byte1 = CH2 control`,
  `byte2 = (trigCoupling << 4) | (trigSrc << 2)`.
- **Per-channel control byte** (`byte0` = CH1, `byte1` = CH2):

  | bit | meaning | value |
  |-----|---------|-------|
  | 0 | bandwidth-limit | **1 = BWL off**, 0 = 20 MHz limit engaged |
  | 1 | GND coupling | 1 when coupling = GND |
  | 2 | **V/div coarse range** | 1 = attenuated high range (vd ≥ 7) |
  | 3 | DC coupling | 1 when coupling = DC |
  | 5 | enable | **always 1** |
  | 7 | converter-input routing | 0 on `byte0`, 1 on `byte1` normally (CH2 base byte `0xA0`); spec 06 §3 |

  Coupling is one field, not three bits: DC → bit3, AC → neither bit1 nor bit3,
  GND → bit1.
- **byte2:** `trigCoupling` high nibble = `0x7` (DC trigger coupling); `trigSrc` =
  0 (C1), 1 (C2), 2 (EXT). A DC-coupled C1-source word has `byte2 = 0x70`.

- Set bit2 for the attenuated high-V/div detents (V/div index ≥ 7, i.e.
  500 mV/div and up); clear it for the sensitive low detents (≤ 200 mV/div).
- Driving a detent = rebuild the **full** relay word (bit2 for the target channel)
  and re-send **both** gain-DAC bytes, so the gain is deterministic regardless of
  the prior detent. After the relay `Emit`, **settle ~400 µs** before writing the
  gain DAC.
- bit2 + the fine gain DAC together give a monotonic analog V/div ladder. This is
  the only coarse control; there is no second per-detent digital post-scale.

### 7.4 Vertical offset DAC (CS3)

The offset DAC moves the captured window's DC centre. It is on the CS3 config
plane and is flushed **only at the bus-idle frame boundary under the single-owner
engine** (never from a panel/render worker, never during a halt window). Like all
CS3/Gpmc writes it goes on the **inherited fd** — see the trap below.

**Registers** (CS3):

| Channel | low byte | high byte (latches) |
|---------|----------|---------------------|
| CH1 | `0x10` | `0x30` |
| CH2 | `0x11` | `0x31` |

**Write order:** low byte first, then high byte (the high byte self-latches; no
separate strobe), then re-assert the CS1 run word `0x35` so the front-end change
leaves the engine coherent.

**Volts → code.** The offset is **input-referred** (the DAC injects a level shift
ahead of the gain stage) and runs at a **fixed codes-per-volt within each V/div
tier** — it is **NOT** scaled by V/div:

```
zero  = per-tier offset-zero (default 0x27ef = 10223; ≈10445 at 1 V/div)
K     = fixed codes-per-volt for the active tier
        (≈100 codes/V attenuated, ≈4392 codes/V sensitive)
code  = clamp( round( zero − K·V ) )      final clamp to [0, 0xFFFF]
```

The V/div dependence is carried by the per-tier calibration gain (proportional to
V/div within a tier), which cancels the V/div term and makes the displacement
input-referred (`V` volts of offset moves the trace `V/VDIV` divisions). The tier
is set by the coarse attenuator (relay bit 2, V/div ≥ 500 mV); the attenuator only
selects the tier and widens the offset-volts clamp — offset is never injected
through it. There is a **single** offset DAC: no second/coarse offset DAC, no
offset relay. Clamp the offset in volts to ±1.6 V (sensitive tier) / ±40 V
(attenuated tier) before forming the code. On the sensitive tier the full ±1.6 V is
clamp-authorized, but the analog front-end saturates before the ADC for large
offsets, so the usable sensitive-tier offset is analog-limited. See
`06-vertical-and-analog.md` §5.2.

The DAC is **inverting**: a positive offset yields a lower code (the trace moves
up). `0 V` programs exactly `zero`.

Inverse (code → volts): `V = (zero − code)/K`, using the active tier's `K`.

> **Trap — inherited fd.** The CS3/Gpmc device must **not** be freshly opened at
> runtime. A fresh `open()` of the node fails (`EFAULT`) post-takeover, because the
> driver's open path is opener-context-dependent. Reuse the fd inherited from the
> boot process tree and **never** close it.
>
> **Locating it:** scan `/proc/self/fd` and pick the descriptor whose `readlink`
> target equals the device node path — that number is the fd the boot chain
> (startup → agent → app, all direct children) already opened and chip-select
> initialised. Wrap that fd **number directly** (do **not** `dup` it — it must
> remain the same open file description as the boot holder) and clear any
> auto-close/finalizer so a stray `Close()` or GC can never drop the single shared
> fd for the whole process tree.

### 7.5 Trigger level DAC (CS3)

The HW trigger comparator threshold is one 16-bit DAC lane, mirrored to a sibling
lane so both comparator references match. Same plane, same frame-boundary
discipline, and same **inherited fd** as the offset DAC.

**Registers** (CS3):

| Lane | low byte | high byte (latches) |
|------|----------|---------------------|
| A | `0x14` | `0x34` |
| B | `0x15` | `0x35` |

> The CS3 `0x35` here is the **level lane-B high byte** — it is **not** the CS1
> run-word `0x35`. Different plane; do not conflate.
>
> The trigger-level DAC is these four CS3 lanes only (`0x14/0x34/0x15/0x35`).
> Registers `0x27–0x2a` are gain-cal (inert for trigger level on the free-running
> engine) and a `0x16` latch is a remote/SCPI path artefact — **neither** is the
> level DAC; do not drive the threshold through them.

**Write sequence** (at the frame boundary, single-owner, inherited fd):

1. `0x14 = lo`, `0x34 = hi`, `0x15 = lo`, `0x35 = hi` (both lanes equal; the high
   byte self-latches).
2. Re-arm the comparator: `CS1 0x00 = 0x80` (twice), then the normal engine
   arm (`0xC0` / `0x57` / `0xC3`). The frame loop does not self-heal a level
   change — the re-arm is required.

A bare `0x14/0x34` poke off this boundary wedges the display; the safety is
serialization + inherited fd + arm-boundary timing + the following re-arm, not a
latch strobe.

**Volts → code.** The level DAC rides the per-V/div cal ladder. The trigger DAC is
**~938 codes/V** — the fit `code = 31434 (0x7aca) − 938·V` (higher level → lower
code), ≈938 codes/div at 1 V/div. The trigger level DAC is a
**distinct DAC from the offset DAC** — a separate CS3 actuator on its own transfer
(the offset DAC uses a fixed codes-per-volt per tier, §7.4). The app implements the 938-codes/V fit, clamped to
`[27000,35000]` (16-bit), exact at 1 V/2 V-div (per-detent map otherwise via the
active cal record); only the on-screen level marker uses the 25-codes/div render
grid. Code `0` means "clear/none".

**Open:** the per-detent level-code map that rides the full cal ladder is not
tabulated; only the 1 V/2 V-div fit is pinned. Drive HW sweeps by raw code.

### 7.6 V/div ladder (detent → volts/div)

Both the coarse-range threshold (§7.3) and the cal-record index depend on the
V/div detent. The driven ladder has 11 detents:

| index | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 |
|-------|---|---|---|---|---|---|---|---|---|---|----|
| V/div | 2 mV | 5 mV | 10 mV | 20 mV | 50 mV | 100 mV | 200 mV | 500 mV | 1 V | 2 V | 5 V |

- Index **7 = 500 mV** is the coarse-range threshold (`≥ 7` sets relay bit2).
- Boot detent = index **8** (1 V/div); the engine does not drive the front-end at
  startup (it keeps the inherited boot analog range until the user turns the knob).
- The cal table holds 12 records per channel (indices 0..11); the ladder drives
  11 detents (2 mV..5 V). The 12th cal slot (10 V) exists in the record table but
  is not a driven detent on this ladder.

---

## 8. Load-bearing constraints

- **`firmdata0` is read-only.** Read the cal file; do not write the live volume in
  normal operation.
- **Per-unit data is not in the firmware.** The gain/offset/level constants exist
  only on the unit's flash. Ship the envelope, layout, and formulae; read the
  values at boot.
- **Accept on the word-0 checksum, and keep the guards when writing.** This app
  reads Block A after the checksum passes (§2.1). A file written for the factory
  app must keep every section guard, or the factory app skips those sections
  silently.
- **Never write the FPGA config port `0x2010000e`** from any cal/DAC path. The
  gain (spidev1.1), coarse-range (spidev1.0), and offset/level (CS3) writes are
  safe precisely because they never touch it.
- **CS3/Gpmc is inherited-fd only.** Never freshly `open()` the CS3/Gpmc node at
  runtime — a fresh open `EFAULT`s post-takeover. Reuse the fd inherited from
  the boot process tree and never close it. This applies to the offset DAC, the
  trigger-level DAC, and the panel-LED latch.
- **CS3 DACs are single-owner, frame-boundary only.** Flush the offset DAC and
  trigger-level DAC only from the engine owner at the bus-idle frame boundary
  (armed+filling, not in a `0xC8` halt), on the inherited fd. A bare poke off this
  boundary, or a second consumer touching the bus during a halt, wedges the
  display. Both DAC writes must be followed by the run-word re-assert / comparator
  re-arm noted above.
- **Re-send both gain-DAC bytes on every change**, and rebuild the full relay word
  for the target detent. Partial writes collapse the other channel's gain or leave
  a stale coarse-range bit.
- **Fall back on failure:** `calibration.dat` → `calibration_bak.dat` → compiled
  defaults, in that order, per §5 (the backup step is this app's own).

---

## 9. Open items

- **Which channel setting selects the alternate offset-zero `+0x12`** (§4.1): a
  two-state channel setting that Self Cal toggles, probably coupling or
  bandwidth limit. Logging the offset DAC while toggling each channel-menu item
  would show it: the zero code jumps between ≈10.4k and ≈32k.
- **The two trigger-coupling modes that add `31 · gain`** to the trigger-level
  code (§3.1) are not named.
- **Trigger-level code map off 1 V/2 V-div** (§7.5): only the 1 V/2 V-div fit is
  pinned; the per-detent map that rides the full cal ladder is not tabulated.

## 10. User calibration

The user's step-by-step guide is [docs/calibration.md](../docs/calibration.md); this section is the reference.

The user calibration (`analog.UserCal` and the `usercal` package in open-sds1000-board) is a
unit's own correction on top of the factory file, which stays untouched. It is `user-cal-cml.json`
(each scope's firmware its own: the SDS1000CML+'s `user-cal-cml.json`, the SDS1000DL+'s
`user-cal-dl.json`, so the two run on one unit, each at its own converter clock, never share one),
beside `scope-settings.json` in the stick's `ota/` directory, read at start after the factory file
and the built-in zero trim. It holds two optional tables, each by V/div step:

```json
{
  "comment": "measured 2026-12-21, inputs shorted; points from a metered supply",
  "zero": {"vdiv_v": [1, 2], "c1_v": [0.0951, 0.18], "c2_v": [0.0843, 0.16]},
  "gain": {"vdiv_v": [0.5], "c1": [1.012], "c2": [0.995]}
}
```

- **zero**: the input-referred volts an input shorted to ground (the probe's tip on its ground clip) sits at with offset 0 V and no trim. It is the
  zero trim's meaning, so a step named here replaces the built-in trim at that step, for both
  channels. Steps the file does not name keep the built-in trim.
- **gain**: a factor multiplying the file's digital gain trim on the analog range the step runs
  (2 and 5 mV/div share the 10 mV range's). Ranges the file does not name keep the factory trim.
- **offset_scale**: each channel's offset-DAC slope at a step, relative to the built-in one (100
  codes/V on the attenuated steps, 4800 on the sensitive ones, where the reference unit measured
  4350–5340 across the steps). It is kept at the factory gain: a gain factor at the step divides it.
  On the reference unit at 0.1 V/div an offset of 3 divisions put the trace about 8 codes off.
- **points**: the known voltages measured, as evidence: channel, step, true volts, what the factory
  calibration read and a comment. A step's gain factor is the fit through its points. Steps are not
  interpolated: each is its own analog range.
- **response**: each channel's measured magnitude response (front end and probe together), at most
  one entry per channel (`ch` 1 or 2): `probe`, uniform grid step `df_hz` (default 4 MHz), linear
  magnitude samples `h` starting at 1 at DC (8–64 points, 0.01–4.0), first −3 dB frequency `f3_hz`,
  measured square fundamental `source_hz` and optional `comment`. Published live in `GET /api/caps`
  (`vertical.chain` and `vertical.chain_f3_hz`) for super-resolution bandwidth compensation.

A file with any fault is refused whole and the factory calibration alone applies (logged):

- a step off the ladder;
- a zero beyond the range's offset reach;
- a gain factor outside 0.8–1.25 (a 10x probe left at 1x, or the wrong range, gives 10, 2 or 2.5);
- lists of different lengths.

The calibration source (`/api/status` `cal_source`) reads `file + user-cal-cml.json` while a user
calibration applies.

The web server carries it:

| Route | Does |
|---|---|
| `GET /api/usercal` | the user calibration in force (`null` without one) |
| `PUT /api/usercal` | a new one: checked, saved and applied |
| `DELETE /api/usercal` | removes it: the factory calibration alone |
| `POST /api/usercal/zero` | measures both channels' zeros at every step with **both inputs shorted to ground** (each probe's tip on its ground clip; an open input floats away on its bias current: on the reference unit 0.1–0.2 mV, 1–3 codes at 2 mV/div): DC, 1x, the offset dithered through 32 values evenly across ±1 ADC code, two records at each. An input with little noise sits on one code, which no number of records averages below; with each reading's applied offset taken off, the dither resolves it to a fraction of a code. An input reading further than half a division from 0 V or spreading more than 2 codes is not shorted: it stops, changing nothing. A reading within twice its standard error of 0 V keeps the trim in use; the others set the trim in use plus the reading. At each step it first reads with the offset at +3 and −3 divisions (16 dither points each): half their difference is how far an offset of 3 divisions misses, and the step's offset scale corrects the slope (kept within twice its error). The zero trim's DAC excursion goes through the slope, so the trim in use is divided by the new scale before the reading is added. A record whose codes spread more than 2.5 is read again, up to three times: on the reference unit about one record in a few hundred left without its converter-core correction. The settings are restored after. It takes about 16 minutes. |
| `GET /api/usercal/progress` | the procedure running: the event it is at and the share of its events done; after it, its result table |
| `POST /api/usercal/point?ch=1&volts=1.532&comment=AA+cell` | gain points from a DC voltage the user knows (a battery or a supply read on a meter, a reference): `ch` 1, 2 or `both` (the same source on both inputs). It is measured at every step where it lands 1.5 to 3.8 divisions from 0 V with the offset at 0 (a 1.5 V cell: 0.5 and 1 V/div), dithered as the zeros are; each step adds a point with what the factory calibration read, and its factor is the least-squares fit through all its points, so each voltage adds to the calibration. A reading spreading more than 3 codes (not steady DC) or 0.8 to 1.25 off the voltage stops it, changing nothing. Measure the zeros first. |
| `POST /api/usercal/response?ch=1&comment=10x+probe` | measures one channel's (`ch` 1 or 2) combined front-end and probe magnitude response from a clean, fast-edged ~1 MHz square wave (0.4–6 MHz, ~50 % duty, ≥ 2 divisions peak-to-peak, unclipped, short ground). Turns the other channel off for full sample rate, sets Normal acquisition, Edge rising trigger in Auto mode and 5 µs/div (keeping the channel's V/div, offset, coupling and probe factor), takes 60 full-rate raw records over `/api/frame.bin?raw=1&lease=raw`, averages the odd harmonics against the inter-harmonic noise floor, resamples onto a 4 MHz grid up to 200 MHz, stores the table for that channel without disturbing zeros, gains or the other channel's response, and restores all settings. Refuses (409, changing nothing) clipped, non-full-rate, low-amplitude, non-50 %-duty or band-limited signals. |

The procedures drive the scope through its own web API (the settings rows and `/api/record.bin`),
as a script would. On the reference unit a zero 0.5 V higher moved the readings down 0.509 V and
0.498 V, and a gain factor of 1.05 scaled a square's swing by 1.050.
