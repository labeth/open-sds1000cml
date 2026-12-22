# FPGA images

Nine images for the EP4CE10F17C8. The app embeds them all (`make app` in
[`../app`](../app/README.md)) and loads the one a feature needs; `general` is
the power-on image. Every trigger is decided in the FPGA; the app only places
the trigger point on the event.

| Image | Adds |
|---|---|
| `general` | UART, I²C and SPI triggers; precision decimation |
| `packet` | ARINC 429, CAN and FlexRay triggers; box decimation |
| `frame` | MIL-1553, SENT and USB (low and full speed) triggers; box decimation |
| `line` | Manchester trigger; box decimation |
| `qualify` | pulse width, slope time and video line triggers, and the zone trigger (four zones around the edge); the symbol trigger for the buses of timed pulses (every protocol but the ten above and MIDI); precision decimation, or picking on asking |
| `stacking` | FPGA super-resolution stacking engine |
| `stream` | continuous capture for gap-free roll and SOUND: decimated or peak-detect (bucket min/max) words, buffered in the SRAM ("drum") and streamed to the host through two ping-pong banks |
| `bits` | the stream image with digital words (each line sliced at its level, sixteen periods a word) for the decoded stream of the symbol trigger's buses, and the record as an analog history ring beside it |
| `fast` | SPI (to a 125 MHz clock), UART (to 62.5 MBd) and I²C (to high-speed mode) decoded and triggered on the samples, with the sequence trigger; decimation by picking |

Every trigger fires at every timebase: the edge trigger, the protocol
receivers, the symbol trigger and the qualifier read the raw samples whatever
the record's decimation, and each fire holds until the record takes it on a
written word (decimated, one clock in many). Decimated, an edge counts once
five consecutive samples (one from each interleaved converter) sit past the
level, so the converters' offsets past a level just beyond a flat line fire
nothing; full rate, software confirms the edge on the record. The zones judge the record's own
words (their buckets span the screen) around the raw edges. The stream image's
crossing marks are the streamed words'. The images with no room for the precision
filter (about 2500 logic elements) decimate by box averages
(`common/box_decim.v`, about 330 with the envelope's integer-byte
extremes): each channel's 2^n samples summed and
written as unsigned Q8.8, as the filter writes; register 30 reads 0x4258 on
them (ADR-TRIGGER-ANY-TIMEBASE). The fast image, whose sample-domain UART
met timing beside the box on no seed, picks every 2^n-th sample instead
(`common/pick_decim.v`, register 30 0x5053). The qualify image keeps the
precision filter and, asked by register 18 bit 5, records picked samples
instead (register 30 0x5041): the BUS view's sampled records ask for them
while a serial trigger reads the raw samples, as the filter's band (a quarter
of the output rate) flattens a fast bus's bits (WS281x at 10 ms/div).

The board around the FPGA (balls, clocks, ADCs, SRAM, GPMC bus, panel,
configuration) is specified in
[`../specs/12-fpga-board-interface.md`](../specs/12-fpga-board-interface.md).

## Stream images

The SRAM has no address bus, only a forward-stepping counter (which its
enable held low clears), so `images/stream/stream_drum.v` serves it like a
drum (ADR-STREAM-DRUM): while the host keeps up, words go from an on-chip
FIFO straight into a free host bank; when the host holds both banks they
spill into a ring in the SRAM, written as bursts (16 junk words, data, a gap)
where the counter passes the write head and read back whole into a host bank
where it passes the read head, the counter rewinding rather than riding a lap
of the whole SRAM. Descriptors record each burst. The control and its block
RAMs run at 125 MHz (block RAM cannot run at 250 MHz); thin register stages
on the 250 MHz clock pair words with the transport. A lost word raises a
sticky fault (register 32 names its source), never a silent gap.

The stream's word rate is bounded by what the host bus drains through its
pauses: the app plans no stream past `decode.StreamBusWords` (2.61M words a
second). A stream need not step in powers of two: the peak bucket and the
digital period take a pace of any whole number of raw words (4 ns; register
29 the low 16 bits, 30 the high 4, latched while idle; register 65 reads
0x5241 and 66/67 the pace back; 0 keeps the decimation's power of two). The
counter source's ramp takes its own pace, a word every N core clocks
(register 46, read back at 68; 0 paces it by the decimator), to measure the
bus's ceiling with every word checked.

While the drum streams, the trigger's edge comparator keeps running on the
decimated words: `images/stream/stream_marks.v` counts the stream's words and
latches the count on each rising or falling crossing of the trigger level on
the trigger channel (register 19 bits 3 and 4 ask for them; registers 54..60
read the capability 0x4D01, each direction's count and its newest word). The
SOUND cycle view and its gate-armed envelope trigger on these marks
(ADR-SOUND): the FPGA decides each crossing, the host only places it.

The `bits` image (ADR-STREAM-BITS) carries `images/stream/stream_bits.v` in
the peak reducer's place (the two do not fit together at 250 MHz): each
channel's raw samples pass a Schmitt comparator at its line's level, and a
period's bit is the level before it flipped when any sample in the period
differs, so a pulse shorter than a period still shows; sixteen periods a line
make a word. Asked by register 19 bit 5 it also runs ring mode
(ADR-STREAM-RING, `images/stream/ring_stamp.v`): the stream stays on chip
and the SRAM holds the record as an untriggered ring of precision words at
its own decimation (register 21), each write stamped with its raw-word time
on the stream's clock; the host's stop freezes it (registers 62/63 the
newest word's time, 61 reads 0x5247), and the app shows the frame the
decoder stopped on in its history.

Board facts the drum relies on (also modelled in `images/stream/sim/`): read
words arrive one pulse late (READ_DELAY 1), so a fresh read starts 17 words
early and a continued read would lose a word; the front end is drained
continuously while the drum runs.

## Two-line buses

SPI's and I2C's receivers, in the general and the fast image, slice each line
at its own level: register 7 holds the first line's (SPI's clock, I2C's SCL)
and the hysteresis, register 59 the second's (SPI's data, I2C's SDA; bits
7:0, banded by register 7's hysteresis). The channels may sit at any offset
and V/div; with one level the second line's swing could lie wholly on one
side of it and nothing would match. The engine plans each from the threshold
learned on its own channel. Images without these receivers do not have
register 59.

## Fast image

The general image's SPI, UART and I2C receivers sample the lines as 125 MHz
levels: SPI reaches a clock of about 20 MHz, the UART counts whole 8 ns ticks
a bit and never re-times (8N1, about 5 MBd with a transmitter's 2 %), I2C
reads SDA to a tick. The fast image decodes all three from the samples
themselves (ADR-SAMPLE-DOMAIN-SPI), on the 125 MHz receiver clock with four
samples a channel per clock (two acquisition words, paired from the 250 MHz
clock), in `images/fast/sample_bus.v`:

- `images/fast/sample_edges.v` finds one line's crossings in the directions
  asked: the first sample at or past the level after a sample beyond the
  re-arm band (the trigger's hysteresis), at most one a receiver clock. A
  direction re-arms once the line has been beyond the band's other edge
  since its last crossing (a Schmitt trigger: the converters sit up to 11
  codes apart, and on a slow edge their samples dip back across the band),
  or after a whole clock beyond the band's own edge (a runt pulse that
  crossed the level but not the band). Each crossing is timed by linear
  interpolation between the two samples around the level, in sixteenths of
  a nanosecond (a six-bit restoring division over three clocks); the other
  line's level (at that line's own level) is taken at the sample nearest the
  crossing plus a delay,
  and the line's own four levels of the clock come out with it. Two
  extractors run: one on the first line (SPI's clock, the UART line, I2C's
  SCL) with the delay of register 58 (the channels' sampling phase, C2
  1.44 ns after C1, and SPI's data delay, in sixteenths of a nanosecond on
  the first line's grid), one on the other (I2C's SDA) with its negation.
- `images/fast/spi_sample.v` frames SPI bytes by an idle gap, as the level
  receiver did, reading the data line at each sampling edge. Register 64
  reads 0x5303 (the level receiver's 0x5301).
- `images/fast/uart_sample.v` starts a frame at a falling crossing of the
  idle line and reads bit k at its interpolated time plus k and a half bit
  times (register 49/50: the bit time in sixteenths of a nanosecond, at
  least 256: 62.5 MBd); with resync (register 48 bit 12) every crossing in
  the frame moves the next bit to half a bit time after it. 5 to 9 data bits
  LSB first (bits 9:6), no, even or odd parity (bits 11:10), the stop bit
  checked: data (kind 2) or an error (kind 4), and uart_trigger.v's match
  over the low eight bits. What a crossing gives on its own (its half bit,
  whether that falls in its clock) is worked out a clock ahead. Register 48
  reads 0x5503.
- `images/fast/i2c_sample.v` takes the two lines' crossings in the order of
  their interpolated times (one held to the next clock when both come in one;
  the ordering takes a clock of its own): SCL's rising crossing reads SDA at
  its time (the bit); SDA's crossing reads SCL at its time and, SCL high, is a
  START (falling) or STOP (rising). Events, metadata and the match are
  i2c_trigger.v's. Register 53 reads 0x4902.

Every receiver publishes its level receiver's events and match, so the
decoded-event transport and the sequence trigger take them unchanged. An
edge reaches SPI's framing eight receiver clocks after its word, the UART and
I2C receivers nine; nothing is counted until words have passed the pipeline,
so a frame never starts mid-transaction after a reset. The app's Go models
(`app/internal/decode/spi_sample.go`, `sample_bus.go`) are the pipelines
clock for clock: their tests drive `images/fast/sim/tb_spi_sample.v` and
`tb_sample_rx.v` with synthetic buses (SPI 1 to 104 MHz in every mode; UART
115200 Bd to 62.5 MBd in every width and parity, 2 % off rate; I2C 100 kHz to
3.4 MHz with open-drain rises) and records of the bench sources, and require
the same edges, events and matches on the same clocks;
`images/fast/sim/tb_top_fast.v` checks the image's top level (registers over
GPMC, both channels, the events and the trigger) against the models.

## Qualify image

`images/qualify/qual_trigger.v` measures a pulse's width between edges at
the trigger level, a slope's time between two levels, or counts the line
syncs after a video vertical sync, in 16-bit counts of ticks of P clocks of
250 MHz (P a power of two up to 65536; an interval whose edges are W clocks
apart counts floor((W-1)/P) ticks), and fires two clocks after the closing
edge. A slope's two levels are crossed on sums of five consecutive samples
(`sum_edge_pair.v`), one from each interleaved converter: the converters sit
up to 11 codes apart in the raw codes, which moved a slow edge's crossings.
`images/qualify/zone_qual.v` keeps, per zone, a running count of buckets
with a sample inside the zone's codes (1024 buckets, a power of two of the
8 ns half clock, in block RAM) and decides from two counts per zone whether
it was entered in its window around the edge; it fires a fixed time after
the edge (the wait plus 48 half clocks), so the app can move the trigger
point back onto the edge. Registers 21, 22, 24 and 26-28 hold the qualifier,
83-92 and 69-73 the zones; register 74 reads 0x5154 and 75 the kinds.

`images/qualify/symbol_trigger.v` (ADR-SYMBOL-TRIGGER) triggers the serial
buses of timed pulses, every protocol without a receiver of its own:
characters after a break or gap (LIN, DMX512, Modbus RTU), pulse widths
(1-Wire, WS281x, DHT, CEC, J1850, the IR codes), Manchester and biphase mark
(RC-5, RC-6, DALI, USB Power Delivery, S/PDIF), clocked lines (PS/2, SWD,
MDIO, SD card, PDI, cJTAG) and the rest of the protocol list in the top
[README](../README.md#serial-protocols). On the 125 MHz
receiver clock, line A (the trigger channel at register 7's level) and line B
(the other channel at register 59's) are sliced from the raw samples. Each run
of the run line (A, or A and B) counts floor((W-1)/2^p) prescaled clocks and,
with its level, addresses a host-written table on a log scale (index {level,
e, m}: the count under 64, else the count's top bit less five and the six bits
below it): a leader code (step s of a leader of up to four runs, or a
separator) and a data code (end, separator, bit 0, bit 1, restart). Bits come
from the runs' data codes, from a unit sampler re-timed to half a unit on
every edge (the line's level or whether an edge came in each unit; with F
units a frame it waits for the next edge: UART characters), or from line B at
the run line's rising or falling edges. The last 64 bits under a mask are
compared at bit K after the leader (and every P bits after it, or every bit);
a match fires and holds until the next arm. Registers 93-108 hold the block
(93 control, 94/95 the unit in 1/256 clocks, 96 period and frame units, 97
phase and K, 98 the table-loaded flag, 99 the table address, 100 an entry,
101-104 the pattern, 105-108 the mask); register 76 reads 0x5359 and 78
counts the matches. The app's Go model (`app/internal/decode/symbol_trigger.go`)
is the block clock for clock (`tb_symbol_trigger.v`), and
`tb_top_qualify.v` checks it through the image's top level.

## Probe images

`probe` and `probepull` (`images/probe/probe_top.v`) are not the app's: the
diagnostics stick loads them on another population of the board
(ADR-DIAG-PROBE). They drive only the ARM bus and the ten encode legs, each
off until register 24 turns it on; every other ball of `balls.txt` is an
input, and `probepull` turns its weak pull-up on (all but the dedicated clock
inputs, which have none). A gate (register 21 starts it, 22 and 23 its length
in clk cycles) records each ball's ever-0, ever-1 and live level (registers
80, 96 and 112 on, sixteen balls a register), and eight channels (64-71 the
ball) count the ball's rising edges on the ball itself and the clk cycles it
was high (32-47). Register 18 reads 0x5052, 19 the ball count and the pull-up
build, 20 bit 1 the encode PLL's lock. On asking, the image also drives what
the acquisition images drive: an SRAM test that fills every word through the
address counter and reads it back (register 26, counts at 72-79), the panel
chain's scan (bits at 12-15) and the key interrupt pulse on F1 (register 25),
and D1, D2, G2 and A11 at the images' levels. Each pair's lanes are registered
on its capture clock and held on asking (register 5, codes at 0-4: a stopped
converter's lanes read 1, so codes are read running), and pair E1's two cores
are captured at 100 MS/s around a chosen ball's rising edge (registers 6-8).
`tb_probe.v` checks the counts, flags, held codes, edge capture, panel scan,
key interrupt and held balls, and that every leg stays off until turned on;
`tb_sram.v` the SRAM test on a fitted, a missing and a stuck-address SRAM.

## Source layout

| Path | Used by |
|---|---|
| `common/` | every image: acquisition top (`top.v`, image features selected by defines), SRAM record and transport, ADC unpack and interleave, front-panel scan, clocks, GPMC slave, ADC lane inputs |
| `trigger/` | every image but stacking: decoded-event queue and transport, sequence trigger, sample timeline, envelope recall, and the shared Quartus project (`project.qsf`, `project.sdc`) |
| `images/<dir>/` | that image's decoders or engine; `frame` takes its sources from `packet/` and `line/`, `bits` from `stream/` (stacking also has its own Quartus project; stream, bits and qualify also use the general image's precision decimator); `probe/` is the diagnostics stick's census image with its own project and top |
| `*/sim/` | testbenches for the sources beside them |
| `comp_square.tcl` | the 1 kHz probe-compensation square on A11, added after the fit |
| `bitstreams/` | the shipping images, the two probe images and `images.json` (seed and sha256 of each) |

## Build

```sh
node --experimental-strip-types fpga/build.ts --image=general|packet|frame|line|qualify|stacking|stream|bits|fast|probe|probepull [--seed=N] [--prepare-only] [--install]
```

Builds into `fpga/out/<image>/` with Quartus 21.1 Lite (`QUARTUS_BIN`, default
`~/intelFPGA_lite/21.1/quartus/bin`). A build publishes only if timing passes;
the stacking image also checks ADC input registers, pin placement and memory.
Each build writes `image.json` beside its `bench.rbf` (seed, sha256, worst
internal slack, the inputs' hashes). The default seed is the shipping one
(`bitstreams/images.json`), so a plain build reproduces the committed
bitstream bit for bit. `--install` copies a passing build into `bitstreams/`
and updates `images.json`. One Quartus flow runs at a time (a lock in
`/tmp`). The images ship compressed (about half an uncompressed image's 368,011
bytes), which halves an image switch.

After the fit, `comp_square.tcl` adds the 1 kHz probe-compensation square on
ball A11 to the acquisition images as an edit of the fitted netlist (46 cells in
free places). The images are nearly full and meet 250 MHz on
few placements; the edit leaves theirs as it is, where the same counter in
`common/top.v` would draw a new one. The build then times the image again and
simulates the added cells from the final netlist with iverilog, and publishes
only an exact 1 kHz at 50 %.

## Simulate

`fpga/sim.sh` runs the self-checking testbenches under `*/sim` and
`images/*/sim` with iverilog. Testbenches a Go test names (driven by fixtures
from the app's Go reference models, and the images' top levels) run in the
app's `go test` instead (internal/board/acq, internal/board/streams,
internal/sramcapture); the top-level simulations (`*TopRTL`) take minutes each
and run in CI's rtl-sim lane.
