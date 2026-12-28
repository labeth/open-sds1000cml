# open-sds1000cml

Open replacement firmware for the **Siglent SDS1000CML+** two-channel oscilloscope (developed on the
SDS1102CML+). It turns a budget 100 MHz scope into a deep-memory protocol and analysis instrument:
both channels at 500 MS/s into a 1 M-sample record, hardware triggers on fifty-two serial protocols,
continuous decoding, super-resolution and a full web interface. It replaces the application on the
scope's ARM processor and the FPGA images that application loads. Nothing is flashed: a power cycle
always brings back the factory firmware.

> ⚠️ **Use at your own risk.** This firmware takes over a mains-powered
> instrument and drives its relays, DACs and acquisition bus. It is for the
> SDS1000CML+ series only. There is no warranty (see [LICENSE](LICENSE) and
> [SAFETY.txt](SAFETY.txt)).

To try it, see [Install, update and remove](#install-update-and-remove); what each release adds and
its known limitations are in the release notes ([2.0.0](docs/release-notes-2.0.0.md), [1.5.1](docs/release-notes-1.5.1.md), [1.5](docs/release-notes-1.5.md), [1.4.1](docs/release-notes-1.4.1.md), [1.4](docs/release-notes-1.4.md), [1.3.2](docs/release-notes-1.3.2.md), [1.3.1](docs/release-notes-1.3.1.md), [1.3](docs/release-notes-1.3.md), [1.2.2](docs/release-notes-1.2.2.md), [1.2.1](docs/release-notes-1.2.1.md), [1.2](docs/release-notes-1.2.md)).

## In action

![The scope's LCD in the BUS workspace: a stopped single record of a 104 MHz SPI flash read (mode 0, clock on CH2, data on CH1) at 100 ns/div, serial trigger on any byte, with the packet list of 0B 00 10 00 00 48 69 20 55 AA 0F F0 0A above the traces: 277 packets in the record](docs/images/scope-bus.png)

**Trigger on the data of a bus, directly on the scope.** The BUS workspace lists each decoded packet in a
fixed hex column with its text beside it, above the traces it was read from, and the serial trigger fires on
any byte (as here) or on the bytes you name. This stopped single record shows a **104 MHz SPI
flash read** (mode 0, clock on CH2, data on CH1) at 100 ns/div: the fast-read command `0B`, the address
`00 10 00`, a dummy byte and the data `48 69 20 55 AA 0F F0 0A` ("Hi U" and test bytes), 277 times in the
record. AUTO found the bus, its 104 MHz clock and the data delay by itself. The clock is above the scope's
100 MHz bandwidth and reaches the screen as a sine; on the scope the FPGA decodes the bus from the
converters' samples, to 104 MHz for SPI ([bench results](#full-speed-protocol-decoding-in-the-fpga)). A SINGLE capture holds 1,048,576 samples a
channel, 2.1 ms at the full 500 MS/s, and every packet in it is listed.

<sub>The pictures were taken on a real SDS1102CML+ with ×10 passive probes on a 3.3 V logic signal source
(an FPGA board). The picture above and the web page's BUS picture show the 104 MHz SPI flash read; the SPI bus in the
other BUS and SCOPE pictures is 200 kHz, mode 0, data on CH1 and clock on CH2, carrying
`48 69 20 55 AA 0F F0 0A` ("Hi U" and test bytes). LCD images are the 800 × 480 screen in the look
the scope starts with.</sub>

### On the scope

Five task workspaces, one per printed F-key on the rail at the right. Pressing the shown workspace's key
again gives its other views: SCOPE switches between Y-T and X-Y, and MEASURE between statistics and all
values; BUS and SPECTRUM open a list on the F-keys (BUS: Packets, Eye diagram, Stream and Visual; SPECTRUM:
FFT, Waterfall, Bode and Sound); COMPARE opens a review from which F5 starts stacking a master (F1 cancels
and nothing is replaced).

| | |
|---|---|
| ![SCOPE Y-T: the 200 kHz SPI bus running at 50 µs/div and 500 MS/s per channel, with data on CH1, clock on CH2 and the decoded bytes under the traces](docs/images/scope-scope.png) | ![SCOPE again: X-Y of a 1 kHz sine on CH1 against a 1 kHz triangle on CH2, with enhanced resolution 63](docs/images/scope-xy.png) |
| **SCOPE:** the 200 kHz SPI bus running at 50 µs/div (500 MS/s per channel), with the decoded bytes under the traces | **SCOPE again:** X-Y of a 1 kHz sine (CH1) against a 1 kHz triangle (CH2), enhanced resolution 63 |
| ![BUS after F2 again: the view list on the F-keys (Packets, Eye diagram, Stream, Visual, Adjust)](docs/images/scope-views.png) | ![The match editor: hex keypad editing the serial trigger's match bytes 48 69 20 55](docs/images/scope-match-editor.png) |
| **BUS again:** the view list on the F-keys (Packets, Eye diagram, Stream, Visual, Adjust) | **The match editor:** hex keypad editing the serial trigger's match bytes (`48 69 20 55`) |
| ![BUS, Eye diagram: a 921,600-baud UART on CH1 alone at 1 GS/s, 93 captures folded, with bit rate, eye height and jitter figures](docs/images/scope-bus-eye.png) | ![BUS, Visual: 31,250-baud MIDI from a song file at 20 ms/div drawn as a piano, with two keys held and one released](docs/images/scope-bus-visual-midi.png) |
| **BUS, Eye diagram:** 921,600-baud UART on CH1 alone at 1 GS/s (93 captures folded), with bit rate, eye height and jitter figures | **BUS, Visual:** 31,250-baud MIDI from a song file at 20 ms/div on a piano (two keys held, one released) |
| ![BUS, Stream: gap-free transcript of a 115,200-baud UART repeating the message, with 409,567 units, 0 errors and 0 lost](docs/images/scope-bus-stream.png) | ![SPECTRUM, Sound: tuner (1000.1 Hz, B5 +21 cents), level meters and the cycle view of the 1 kHz sine](docs/images/scope-sound.png) |
| **BUS, Stream:** gap-free transcript of a 115,200-baud UART repeating the message (409,567 units, 0 errors, 0 lost) | **SPECTRUM, Sound:** tuner (1000.1 Hz, B5 +21 cents), level meters and the cycle view of the 1 kHz sine |
| ![SPECTRUM: FFT of a 1 MHz square wave with the peak table of the odd harmonics H1 to H9](docs/images/scope-spectrum.png) | ![SPECTRUM, Waterfall: a square wave stepped between 2.5 and 5 MHz (the black bands are the source being reloaded between steps)](docs/images/scope-spectrogram.png) |
| **SPECTRUM:** FFT of a 1 MHz square wave and the peak table of its odd harmonics (H1 to H9) | **SPECTRUM, Waterfall:** a square wave stepped between 2.5 and 5 MHz (the black bands are the source being reloaded between steps) |
| ![SPECTRUM, Bode: eight points from 1 to 50 MHz with the same square wave on both channels, CH1 as reference and CH2 through its 20 MHz bandwidth limit (−3 dB at 25 MHz, −7 dB at 50 MHz)](docs/images/scope-bode.png) | ![MEASURE: statistics of Vpp and frequency on both channels over 536 captures of the 1 MHz square wave](docs/images/scope-measure.png) |
| **SPECTRUM, Bode:** eight points from 1 to 50 MHz, CH1 reference and CH2 through its 20 MHz bandwidth limit (−3 dB at 25 MHz, −7 dB at 50 MHz) | **MEASURE:** statistics of Vpp and frequency on both channels (536 captures of the 1 MHz square) |
| ![MEASURE again: every value of both channels on the 1 MHz square (rise below 4 ns, overshoot from the probes' ground leads)](docs/images/scope-measure-all.png) | ![COMPARE, stacking a master: averaging 46 of 64 captures of the 115,200-baud UART](docs/images/scope-compare-stacking.png) |
| **MEASURE again:** every value of both channels (rise below 4 ns, overshoot from the probes' ground leads) | **COMPARE again, then Start:** stacking a master (averaging 46 of 64 captures of the 115,200-baud UART) |
| ![COMPARE: the 64-capture master of the 115,200-baud UART in REF A and its mask testing live captures (pass 129, fail 0)](docs/images/scope-compare.png) | ![The BUS settings sheet with the SPI decoder's rows, the live preview and help](docs/images/scope-sheet-bus.png) |
| **COMPARE:** the 64-capture master in REF A and its mask testing live captures (pass 129, fail 0) | **A settings sheet:** the BUS sheet with the SPI decoder's rows, live preview and help |

### In a browser

The web UI at `http://<scope>/` has the scope's five workspaces and SOUND as a sixth (Alt+1 to Alt+6). The plot takes
most of the page, the workspace's own settings stand in a column at its right, and a strip at the bottom
holds run control, timebase, channels and trigger; All settings (Ctrl+,) lists every control. A workspace's
key pressed again gives its other views, as on the scope: BUS and SPECTRUM list them.

| | |
|---|---|
| ![Web SCOPE workspace: the 200 kHz SPI bus, measurements and trigger panel with the serial trigger armed](docs/images/web-scope.png) | ![Web SCOPE in X-Y: the 1 kHz sine on CH1 against the 1 kHz triangle on CH2](docs/images/web-xy.png) |
| **SCOPE:** the SPI bus, measurements and trigger panel (serial trigger armed) | **SCOPE again:** X-Y of the 1 kHz sine and triangle |
| ![Web BUS workspace: the stopped record of the 104 MHz SPI flash read with the packet table](docs/images/web-bus.png) | ![Web BUS eye diagram of the 921,600-baud UART with its histogram](docs/images/web-bus-eye.png) |
| **BUS:** the stopped SPI record with the packet table | **BUS, Eye:** the 921,600-baud UART eye diagram and histogram |
| ![Web BUS Visual view: MIDI piano roll following the song (271 messages)](docs/images/web-bus-visual-midi.png) | ![Web SOUND workspace: tuner, meters and two cycles of the 1 kHz sine](docs/images/web-sound.png) |
| **BUS, Visual:** MIDI piano roll following the song (271 messages) | **SOUND:** tuner, meters and two cycles of the 1 kHz sine |
| ![Web SPECTRUM: FFT of the 1 MHz square wave with the peak table (eight peaks)](docs/images/web-spectrum.png) | ![Web SPECTRUM, Waterfall: the stepped square wave, 200 rows](docs/images/web-spectrogram.png) |
| **SPECTRUM:** FFT of the 1 MHz square with the peak table (eight peaks) | **SPECTRUM, Waterfall:** the stepped square wave (200 rows) |
| ![Web SPECTRUM, Bode: plot and point table for the 20 MHz bandwidth limit of CH2](docs/images/web-bode.png) | ![All settings open over the SCOPE workspace](docs/images/web-allsettings.png) |
| **SPECTRUM, Bode:** plot and point table (the 20 MHz limit of CH2) | **All settings:** open over the SCOPE workspace |
| ![Web MEASURE: statistics of the 1 MHz square wave](docs/images/web-measure.png) | ![Web MEASURE, All values: every measurement of both channels on the 1 MHz square](docs/images/web-measure-all.png) |
| **MEASURE:** statistics of the 1 MHz square | **MEASURE again:** all values of both channels on the 1 MHz square |
| ![Web COMPARE: REF A, the mask test counting (pass 1773, fail 0) and the difference figures](docs/images/web-compare.png) | |
| **COMPARE:** REF A, mask test counting (pass 1773, fail 0) and the difference figures | |
| ![Web SCOPE, super-resolution raw stack: a 50 MHz 3.3 V square wave on CH1 alone at 1 GS/s stacked to a 32 GS/s grid, shown as a 6.0 V peak-to-peak sine](docs/images/web-stack-raw.png) | ![Web SCOPE, super-resolution stack compensated with the measured probe response (200 MHz target): the same 50 MHz 3.3 V square wave, 4.0 V peak to peak with the shoulders of a square wave](docs/images/web-stack-comp.png) |
| **Super-resolution, raw:** 50 MHz 3.3 V square wave on CH1 at 1 GS/s stacked to 32 GS/s, shown as a 6.0 V peak-to-peak sine | **Super-resolution, compensated:** with the measured probe response (200 MHz target), 4.0 V peak to peak with the shoulders of a square wave |

The last two pictures show a 50 MHz 3.3 V square wave on CH1 alone at 1 GS/s, stacked in the page onto a
32 GS/s grid. Raw, the scope and ×10 probe show it as a 6.0 V peak-to-peak sine: the probe's ground lead
resonates near 52 MHz (+4.0 dB), and the third harmonic at 150 MHz is 7.5 dB down. Compensated with the probe
response the scope measured itself during user calibration (200 MHz target), the same stack reads 4.0 V peak
to peak with the shoulders of a square wave: its first and third harmonic in their right proportion.

### On a phone

`http://<scope>/r` is a remote for the scope's settings: it shows no waveform and never opens
anything on the scope's screen (see [Phone remote](#phone-remote)).

| | | |
|---|---|---|
| ![Phone remote Home: big tiles for time/div, trigger level and V/div, the workspace chips, Run/Stop, Single and Auto](docs/images/remote-home.png) | ![Phone remote in BUS: the match bytes and serial trigger tiles](docs/images/remote-bus.png) | ![Phone remote Menus: every settings tab, with search](docs/images/remote-menus.png) |
| **Home** | **BUS:** match bytes, serial trigger | **Menus:** every tab, with search |
| ![Phone remote Time/div sheet: typed entry with units](docs/images/remote-sheet.png) | ![Phone remote History: four changes from the phone and from the scope's knob, each with Undo](docs/images/remote-history.png) | ![Phone remote Keys: the knob pushes and keys, and the phone's keep-awake and fullscreen](docs/images/remote-keys.png) |
| **Time/div sheet:** typed values with units | **History:** four changes from the phone and the scope's knob, each with Undo | **Keys** and the phone's settings |
| ![Phone remote Sound tab: the tuner with cents, the level meters and the Listen button](docs/images/remote-sound.png) | | |
| **Sound:** tuner, meters and Listen | | |

## At a glance

| | |
|---|---|
| **Channels** | 2, sampled together |
| **Sample rate** | **500 MS/s per channel**, real time, on both channels at once; **1 GS/s** with one channel on, at timebases that record every sample and with the trigger on that channel |
| **Record length** | **1,048,576 samples per channel** at full rate (2,097,152 with one channel at 1 GS/s), captured on every acquisition; the full record is read on STOP or SINGLE |
| **Live display** | **40–48 pictures/s** on the LCD from 200 ns/div to 50 µs/div, about 40 with an SPI bus decoded, 26 at 500 µs/div and 11 at 5 ms/div; an open web page leaves the LCD about nine tenths of that and gets about 13 pictures/s itself |
| **Precision mode** | 16-bit filtered samples at slow timebases; decimation ×16 to ×1,048,576 for long records |
| **Super-resolution** | up to a **×64 time grid** (31.25 ps), in software or stacked in the FPGA, with per-channel probe response compensation from user calibration |
| **Timebase** | 1 ns/div to 50 s/div |
| **Roll mode** | AUTO at 10 ms/div and slower scrolls continuously, from captures or as a gap-free stream buffered in the scope's SRAM |
| **Vertical** | 2 mV/div to 10 V/div; DC, AC or GND (AC and GND applied to the samples); 20 MHz bandwidth limit; probe ×1, ×10 or ×100 |
| **Serial protocols** | **52**, each with a hardware trigger and decode, and AUTO detection for all but Morse ([list](#serial-protocols)) |
| **Streaming decode** | **continuous, gap-free protocol decoding**, not one capture at a time: each line sliced in the FPGA and streamed at up to 2.61M words a second; 921,600-baud UART ran for 3 minutes without losing a byte |
| **Analysis** | 18 automatic measurements, cursors, math, FFT, waterfall (spectrogram), Bode, eye diagram and jitter, mask test, bus layers, BUS Visual, SOUND (audio meters, tuner, envelope, modulation, harmonics, Listen) |
| **Interfaces** | web UI in any browser, phone remote, SCPI over VXI-11 (LAN), the scope's own LCD and front panel |

## Acquisition

* **Full-depth capture on both channels.** Every acquisition fills the scope's 2 MiB SRAM: 1 M
  samples per channel at 500 MS/s, 2.1 ms. While running, only a display-sized view of it is read,
  so the screen keeps up; **STOP or SINGLE reads the full record** (with a loading indicator), which
  can then be zoomed, measured, decoded and exported at full resolution. SINGLE shows its capture at
  once, as a live frame, and stops; the full record of that same capture follows. Changing V/div,
  offset or timebase on a stopped record redraws it from memory.
* **Fast readout.** An isolated bus worker reads the FPGA by DMA into a ring shared with the app.
  For the live view the FPGA sends an 8 KiB min/max envelope instead of the 2 MiB record, while the
  full record stays in the SRAM for STOP, SINGLE and detailed review.
* **Calibrated five-way interleaving.** Each channel runs five 100 MS/s converters in turn. Per-core
  correction removes the interleave pattern (the comb drops from 11 codes to 0.15). The scope measures
  each core's offset and gain from its own records, so it fits any unit, not only the one it was
  developed on.
* **Your own calibration on top of the factory's.** `user-cal-cml.json` on the stick holds a unit's
  own zeros, offset slopes, gain factors per V/div step and each channel's probe frequency response,
  which the scope measures itself; the factory file is never written. For the probe response, feed a
  clean fast-edged square of about 1 MHz and start it from the page's super-resolution pane
  (**Measure**) or `POST /api/usercal/response?ch=1` (one-channel full-rate records, odd harmonics up
  to 200 MHz); each table belongs to that probe, its ground lead and that channel. **[How to
  calibrate your scope](docs/calibration.md)** walks through it (about 16 minutes with shorted
  probes, a few measured DC voltages, and the optional probe response).
* **Converters checked.** About one FPGA load in a hundred leaves some converters not converting,
  which would put a fake pattern at a fifth of the sample rate under every capture. The scope restarts
  the converters' encode clocks after every load and reads the ten cores; it reads them again
  every minute and whenever a full-rate record shows a core holding one code, and brings stuck
  ones back (an encode restart, then reloading the image). If they stay stuck, a notice on the LCD and the
  line under the web page's plot name them ("ADC fault: converter E2 not converting - restart the scope") and
  `/api/status` carries `adc_fault`; `adc_recoveries` counts the ones brought back.
* **Precision samples.** At slow timebases the FPGA decimates by a power of two, ×16 to ×1,048,576,
  through a CIC filter, 3 dB down at 0.262 of the resulting sample rate, whose steps do not overshoot.
  It keeps 16-bit samples, so a slow record gains resolution instead of aliasing. The UI shows the
  resulting bandwidth and bit gain, and spectra are corrected for the filter's droop. The rounding to codes, the extremes of a record and of each drawn
  column and the interleave correction run on the CPU's NEON unit.
* **Modes:** normal, peak detect, average, enhanced resolution (ERES) and precision. The status line
  names the mode only as what is recorded, and a mode that a setting rules out says so.
* **Live min/max envelope:** the FPGA reduces the screen to 4,096 min/max points, so narrow events
  stay visible at any zoom. Zoomed in until fewer of those points than pixels are shown (the LCD
  from 10×, the web page alike), the zoomed stretch of the same capture is read again at full
  detail, a min/max pair per column: a 1 MHz square at 200 µs/div zoomed 50× shows its 40 cycles,
  not the screen's points stretched. The points are put back in time order, so protocol decode,
  masks and trigger placement run on live frames too. The FFT takes 8,192 to 16,384 filtered
  samples, or up to 32,768 at the full rate at 5 µs/div and faster; eye diagram and super-resolution
  read raw samples while in use.
* **Roll mode.** In AUTO at 10 ms/div and slower the view scrolls instead of waiting for a
  trigger. By default (Roll: Chunked) it is built from back-to-back decimated captures, so a
  timebase change responds at once; the gaps between captures are left empty in the trace,
  and measurements, decodes and the FFT do not read across them. Roll: Stream (the Time tab on the scope; SCOPE, Horizontal on the web)
  switches to **gap-free streaming** on the FPGA's `stream` image: every averaged (or min/max)
  sample reaches the ARM, with the scope's SRAM as the stream's buffer, so a pause of the host
  loses nothing; a loss is reported, never silent.
* **Responsive controls:** front-panel keys and lamps answer even during a long readout; a LOADING
  indicator (LCD and web) shows while a record is being read.
* **The LCD, the acquisition and the web page share one core, the LCD first.** The panel refreshes
  at 52 Hz, so the LCD draws at most 52 pictures a second: as many as the core allows, a new
  spectrum in each, the acquisition slowed (never under 20 frames a second) only while the LCD falls
  behind it. A web page gets at most 25 frames a second, and on a busy core one for every three LCD
  pictures (never under 8 a second; twice that for half a second after a setting made on the page),
  so an open page leaves the LCD nine tenths of its pictures. While a tool on the page collects raw
  captures (super-resolution, the eye) on a busy core, the page's picture drops to 5 a second and
  the tool gets as many captures as a fixed share of the core pays for.

## Triggering

* **Every trigger is decided in the FPGA**, at every timebase; the app only places the trigger point
  exactly on the event. The edge trigger, the qualifiers and the protocol receivers read the
  converters' raw samples whatever the record's decimation. On a decimated record an edge must hold
  for a sample of every converter (10 ns), so a level just above a flat top does not fire on the
  converters' offsets.
* **Edge** with sub-sample placement: 0.19 ns peak-to-peak edge wander at 5 ns/div.
* **Pulse width, slope and video** (PAL / NTSC, line select): the `qualify` FPGA image measures the
  width or slope time in 4 ns ticks and counts video lines, and fires on the event.
* **Auto, normal and single** modes; holdoff up to 10 s; force trigger.
* **Protocol triggers** for all fifty-two protocols. Match a byte, word, address, ID or frame
  pattern, with masks and wildcards. The first ten have their own receivers in the FPGA (MIDI uses
  the UART's); the other forty-one share one programmable block in the `qualify` image (the symbol
  trigger), which times each run of a line, classifies it through a table the app writes and matches
  a 64-bit window.
* **Sequence trigger:** chain up to **32 protocol events**, including **trigger on error**.
* **Zone trigger:** draw up to four boxes on the screen that the waveform must cross or avoid; the
  FPGA keeps a history of where the signal was and decides each edge.
* **Mask test:** build a golden mask from live frames with time and voltage tolerances. Count
  failures or stop on the first one, and browse the failure gallery.

## Serial protocols

Fifty-two protocols (USB low and full speed count as one), each with an FPGA trigger, a decoder (on the
scope and, the same, in the web UI) and a decoded stream, and AUTO detection for all but Morse:

UART, I²C, SPI, CAN / CAN FD, FlexRay, ARINC 429, MIL-STD-1553, SENT, Manchester, USB low and full
speed, LIN, DMX512, MIDI, Modbus RTU, 1-Wire, WS281x, DHT / AM230x, HDMI-CEC, SAE J1850 VPW, IR NEC,
IR Sony SIRC, IR RC-5, IR RC-6, DALI, USB Power Delivery, S/PDIF, PS/2, SWD, MDIO, Wiegand, quadrature
encoder, stepper STEP/DIR, PWM, PT2262 / EV1527 remote codes, Oregon Scientific OOK, ISO 14443 Miller,
Morse, DCF77, EM4100, EM4305, T55xx, STM8 SWIM, SDQ, PJON (PJDL), DSI, Qi, SD card (SD mode), AVR PDI,
cJTAG, Maple bus, digital caliper, IR multi-protocol (Samsung, JVC, NEC16/42, Kaseikyo, Matsushita,
Denon).

The scope loads the FPGA image a protocol needs by itself. The first ten have receivers of their
own:

| Protocol | FPGA image | Highlights |
|---|---|---|
| UART | general; fast past 5 MBd or not 8N1 | 5 to 9 data bits, parity; to 62.5 MBd decoded on the samples |
| I²C | general; fast in high-speed mode | 7-bit address, direction, data bytes; to 3.4 MHz on the samples |
| SPI | general; fast past 20 MHz | all four modes, both bit orders; to 104 MHz on the samples, with a data delay |
| CAN / CAN FD | packet | Classic CAN CRC check; CAN FD ID/data decode (CRC not checked) |
| FlexRay | packet | header and payload; header CRC |
| ARINC 429 | packet | masked 32-bit word |
| MIL-STD-1553 | frame | 16-bit words; parity |
| SENT | frame | tick-calibrated nibbles; CRC |
| Manchester | line | IEEE 802.3 and Thomas conventions |
| USB low and full speed | frame | PID and payload bytes |

MIDI uses the UART's receiver; the other forty-one are on the `qualify` image's symbol trigger.

* **Auto** detects the bus once from a sampled capture at any timebase and fills the protocol,
  channel roles, rate, SPI mode and bit order into the decoder settings, where the LCD, the web page
  and the phone show and edit them; then it steps to a timebase whose live view reads the bus, and
  says so. Everything (the decode, the packet list, the stream, the serial trigger) runs on those
  settings. When they stop decoding for about two seconds at the timebase they decoded at (the
  probes moved to another bus), Auto detects again. It looks at a decimated capture first, so UART,
  I2C, SPI, SENT and ARINC 429 are named soonest; buses that need the full sample rate (Manchester,
  MIL-1553, CAN, USB, FlexRay) take longer.
* **AUTO in BUS** scans for the bus anew and frames it for reading: the vertical fitted with the
  threshold midway, the hardware trigger on the start of each frame (I2C's START, SPI's first word
  after its idle, CAN's SOF, a MIL-1553 command word, the first UART character after an idle gap,
  ...), the trigger near the left and whole messages on screen with every bit resolved. On the
  bench, over ten buses, AUTO named the right one on 400 of 400 presses, in 4 to 5 s as a rule and 8
  s at most; its trigger is armed a little later when the protocol's FPGA image has to load.
* **Decode before frame rate in BUS:** where the live view is too coarse for the bus (an envelope at
  a slow timebase, or the roll view: a 115200 Bd UART at 10 ms/div), BUS reads records sampled just
  finely enough for the bus instead and decodes them; the timebase or the bus changing tries the
  fast live view again first.
* **Bus layers:** application decoders stacked on a decoded bus, as sigrok's: SPI flash, SD card, AVR ISP,
  radios, network chips, converters and sensors on SPI (22); EDID, clocks, EEPROMs, port expanders and
  sensors on I²C (16, with by-address and address-filter views); S.BUS, ARM trace, a Bluetooth module and
  Amulet displays on UART (6); the 1-Wire ROM layer and three 1-Wire devices; CFP modules on MDIO; USB
  requests. The BUS sheet's Layer row picks one, or Auto names it from the packets.
* Hex, ASCII and combined views, and a watch buffer with regex search.

## Decoded streams

BUS's Stream view decodes the bus continuously, not one capture at a time, into a scrolling
transcript on the LCD, the web page and the phone; leaving the view ends the stream. It runs until it is
stopped by hand, errors counted, or on request until a value or a decode error, and then shows the full-rate record around the event.

* **The first ten and MIDI** stream from their FPGA receivers' decoded events, with
  the full-rate record kept for every frame. UART at **921,600 baud ran lossless for 3 minutes**
  (16.6 M bytes); at higher rates a lost event is marked, never silently dropped.
* **The symbol trigger's buses** stream on the `bits` image: each line sliced at its level in the
  FPGA, sixteen periods a word, at a period of any whole number of 4 ns raw words, down to 24 ns a
  period on both lines at the bus's ceiling of 2.61M words a second. The SRAM holds the stream's
  backlog, so the host's pauses lose nothing. A protocol streams **gap-free** where the scope's CPU
  decodes it as fast as it comes, and as **captures** (back-to-back records armed on the symbol
  trigger, with the share of the signal time they read) where it cannot: the dense ones (SWD, MDIO
  and Maple at a 1 MHz clock, WS281x, SWIM). The BUS sheet's Stream mode row, the LCD and the web
  page say which. Carrier lines (IR remotes, RFID tags) stream as min/max words.
* **A stream stopped on a value shows the event itself.** On the slower buses (DMX512, 1-Wire, LIN,
  J1850, Modbus, CEC) the FPGA keeps an analog history ring of 0.5 to 2.1 s beside the stream; the
  stop freezes it with the trigger on the decoded frame. Faster buses show the full-rate record of
  the value's next occurrence. These buses stop on a value or by hand, not on an error: the symbol
  trigger has no error token.
* **Decode in this browser** (a checkbox on the web page's Stream view): the scope sends the digital
  stream's words and the page decodes them in a web worker, frame for frame as the scope does, so
  the dense buses stream gap-free too. The scope's transcript, LCD and phone show the page's frames,
  and the scope decodes again a few seconds after the page lets go.
* **BUS Visual** (the Visual view) draws the bus as what it carries: MIDI as a piano, the notes
  falling onto its keys and sounding in the browser (and recorded to a `.mid` file); digital audio
  (S/PDIF, I2S) with its spectrum, distortion and noise; DMX levels; a PS/2 keyboard or mouse; an LED
  strip; an IR remote's buttons; a PWM gauge or servo; an encoder's or stepper's dial; a caliper's
  reading; the DCF77 time; LIN and CAN frames (CAN signals from a DBC file); the USB PD contract;
  Wiegand cards; a bus layer's values. A bus streamed gap-free is followed whole; one streamed as
  captures shows what the captures hold.

## Full-speed protocol decoding in the FPGA

The `fast` FPGA image decodes SPI, UART and I²C from the converters' own samples instead of 125 MHz
line levels. Each line's crossings are found in the raw 2 ns samples and timed to a sixteenth of a
nanosecond by interpolation; the receivers read the bits at those times. A byte trigger decided in the
FPGA fires on the matched frame, and the decoded stream carries every byte.

| | Bench source | FPGA trigger | Decoded in the FPGA |
|---|---|---|---|
| **SPI** | 104 MHz flash fast-read look-alike, its data settling 6.7 ns after the launching edge; and 10 to 104 MHz with data on the other edge | `OPEN`: every record's trigger 6 to 8 acquisition words after the receiver's match | 3,947 of 3,947 bursts exact at the eye's middle (none at the edge); 4,945 of 4,945 at 104 MHz |
| **UART** | 62.5 MBd in 8N1, 7E1 and 9O1, characters back to back; the same line inverted | `-SDS`, and a counting character on the inverted line | 3,961 bursts of 32 characters (8N1) and 3,982 (9O1), 0 errors; 10, 25 and 50 MBd as well |
| **I²C** | 3.4 MHz high-speed mode: a ten-bit address, a repeated START, NACKs | a read of address 0x50; a write of `00 10` | 3,799 transfers, 0 errors; 100 kHz, 400 kHz and 1 MHz as well |

All three run in one `fast` image. The general image's receivers stay for everything they read: UART to
about 5 MBd 8N1, I²C to fast-mode plus, SPI to about 20 MHz. Past that, or with **Receiver = Samples**
on the BUS sheet, the scope loads the fast image by itself. Detection names these buses too: a 62.5 MBd
UART and high-speed I²C.

**SPI data delay.** A flash read at 104 MHz puts its data out 6 to 8 ns after the clock edge that
launches it, most of a period late. The BUS sheet's **Data delay = Auto** reads the record's data eye:
every data transition between clock edges gives its phase, and the eye is the widest phase interval
holding none. The receiver reads the data at the middle of that interval, and the row shows the delay
and the timing margin left on each side.

## Analysis

* **18 automatic measurements:** Vpp, Vmax, Vmin, Vmean, Vrms, AC rms, Vtop, Vbase, amplitude,
  overshoot, preshoot, frequency, period, duty cycle, rise time, fall time, +width and −width.
  On the live min/max view, rise, fall and over/preshoot come from two short full-rate reads
  around the trigger edge and the next edge the other way (twice a second, a few milliseconds
  each); so do the frequency, duty, widths and mean of a signal faster than the min/max points
  resolve (a 1 MHz square at 200 µs/div). The statistics count each reading once.
* **Cursors** in time and voltage, with Δt, 1/Δt and ΔV. They stay on the signal: a timebase, V/div,
  offset or zoom change moves them with the waveform (an arrow marks one off the screen), so Δt and ΔV
  keep reading the same edges and levels.
* **Math:** CH1 − CH2, CH2 − CH1, CH1 + CH2, CH1 × CH2, and carrier removal using FFT peaks.
* **FFT** with a peak table (up to 64 peaks; a peak you pick on the web follows its tone within a few
  bins; when the tone is gone it reads greyed as lost for 3 s, then is cleared), harmonics and THD.
  The LCD takes two 8,192-point spectra for each picture (about 15 pictures a second).
* **Waterfall** (spectrogram): the spectrum over time; each capture paints a row for every
  2048-point stretch of its record.
* **Bode:** gain and phase of a circuit against a log frequency axis, from its input on one channel
  and its output on the other while a source steps through the frequencies.
* **Eye diagram and jitter:** software clock recovery; TIE rms and peak-to-peak, RJ / DJ split,
  period and cycle-to-cycle jitter, eye height and width; TIE histogram and spectrum.
* **Super-resolution:** stacks repeated edges on a time grid up to ×64 finer than the sample period,
  with interpolating, cubic or drizzle kernels, or on a UART byte the FPGA triggers on. The **FPGA
  stacking image** accumulates the hits in hardware, streaming the record through its scan four
  samples a clock, using the same captured records across every tile to avoid acquisition-dependent
  seams. Once a channel's probe response has been measured in [user calibration](docs/calibration.md),
  the scope publishes that table to the page, which compensates each channel's stack with its own
  table (without a measured table the compensation row is not offered). The table belongs to that
  probe, its ground lead and that channel, and a ringing source is measured as part of the chain; on
  this unit's ×10 probe the chain measures flat to 10 MHz, +4.0 dB at 52 MHz and −3 dB at 73 MHz.
* **SOUND** (SPECTRUM's Sound view on the LCD, its own workspace on the web page, the Sound tab on
  the phone): both channels streamed gap-free at 61 kSa/s; level meters against dBu, dBV or a preset
  reference (Eurorack, line levels, guitar); a tuner with cents, strobe and pitch over time, V/oct
  tracking and a drift log; envelope (ADSR) capture; tremolo, vibrato and FM index; the audio spectrum
  with harmonics and THD; input against output (gain, phase, delay, added distortion, XY transfer); a
  pitch-locked cycle view on the FPGA's edge marks; and Listen, the stream played in the browser.
  STOP freezes a take of up to 15 s to scroll, measure and replay; SINGLE and NORMAL take one around
  an edge the FPGA marks. The stream and the other workspaces share one acquisition: while a web or
  phone SOUND page holds it, the LCD says so, and AUTO (or any other key) takes it back.
* **Reference waveforms** (two), **persistence**, **XY mode** and **freeze**. REF A and B live on the
  scope: one stored on the LCD, the web page or the phone shows on all three, and the web's difference
  readout compares the live trace with the scope's references.
* **AUTO frames the signal for the workspace:** SCOPE two cycles with the swing on about six
  divisions; MEASURE at least ten cycles, with the cursors on one period and on the top and base, and
  SPECTRUM at least 50 (the marker on the fundamental),
  both with the largest swing that stays on the screen; COMPARE takes the setup of the mask or
  reference so the live trace sits on it; BUS frames the bus (above). A trace left past the screen's
  edge steps to a coarser V/div, and the notice says what AUTO did ("AUTO: 2 cycles, CH1 500 mV/div").
  AUTO on the web page frames for the workspace the page shows, whichever the LCD shows.

## Connect and control

* **On the scope itself:** the LCD and the real front-panel keys and knobs, as five task workspaces
  (SCOPE, BUS, SPECTRUM, MEASURE, COMPARE) on F1 to F5. A workspace's key again shows its other view,
  or the list of its views on F1 to F4 in BUS and SPECTRUM. MENU and the printed keys open settings
  sheets with every option written out, in tabs (Trig, CH1, CH2, Time, Acquire, View, Sound, Measure,
  Cursors, Compare, Bus, File, Sys); Help opens the Sys tab (system settings, the version and a guide
  to the workspace, the sheets and the keys). DISPLAY, with no sheet open, gives the plot the whole
  screen, and again gives the workspace back. Horizontal Position moves the trigger in every workspace
  and its push centres it (in the Sound view it sets the cycles drawn, or scrolls a take). Adjust and
  its push do what the bottom line names for the view (packets, FFT peaks, eye threshold, cursors,
  ...): in BUS, push Adjust to pick a byte from the packets and push it again to trigger on it.
  Settings are kept across restarts.
* **Looks:** the View tab sets the colours (Leaf, Flint, Birch, Copper or Fjord), the mode (Night, Day,
  High contrast or Dark room), colour-blind traces and the typeface (Standard, Mono, Serif, Condensed or
  Rounded), each on its own. The scope starts in Flint, Night, Condensed. The web page and the phone wear
  the scope's colours, and the web page sets the same choices. A saved setup and Default Setup leave them
  as they are.
* **Web UI** at the scope's address (ports 80 and 8080) in any browser, with WebGL rendering and every feature above. It is laid
  out as the scope's five task workspaces plus SOUND: SCOPE, BUS (decode with a packet table, trigger
  on bytes, log, eye diagram, stream, visual), SPECTRUM (FFT, harmonics and THD, waterfall, Bode),
  MEASURE (statistics, cursors, mask test), COMPARE (references, math, difference readout, stacked
  master) and SOUND. Alt+1 to Alt+6 switch, and the shown workspace's key again shows its other view
  or lists its views. A strip with run control, timebase, channels and trigger stays at the bottom, and
  All settings (Ctrl+,) lists every setting and shows where it lives.
* **Phone remote** at `/r` (below).
* **Export:** PNG, CSV, sigrok `.sr` (opens in PulseView, with thresholded logic channels), VCD and
  WAV. A channel displayed inverted exports as shown (its volts negated, named in the CSV and VCD
  headers); SCPI `WF?` keeps the acquired volts, and `Cn:INVS?` tells a script the display is
  inverted.
* **SCPI over VXI-11** (LAN): Siglent / LeCroy short-form commands, including `WF?` waveform
  transfer with a WAVEDESC header and `SCDP` screenshots, so existing Siglent scripts and VISA tools
  work. `*IDN?` answers as the factory firmware does.
* **Safe updates:** an on-device agent installs new versions over the network into A/B slots and
  rolls back automatically if a version fails its health check. Nothing is written to the scope's
  flash.

## Phone remote

Open `http://<scope>/r` on a phone (the LCD shows the scope's address; the web UI's top bar links it). The
remote changes the scope's settings without opening anything on the scope's screen, which confirms each change
with a short REMOTE line. It shows settings only, no waveform. Several phones can use it at once.

* **Home:** big tiles (time/div, trigger level, V/div and the workspace's own settings), each with two buttons
  that name the value they go to; the workspace chips (the active one again: its next view); Run/Stop, Single
  and Auto.
* **Menus:** every settings tab and row, with search that knows everyday words ("averaging", "screenshot");
  a long press pins a row to Home.
* **History:** every change, from the phone (as the scope reports what each of its calls changed), the scope or
  another phone, with undo; the tab's badge counts what is new since you last looked. What the scope sets
  itself as a result (the memory depth a timebase brings, "(auto)") is part of the change that caused it: one
  entry, and one undo reverts both.
* **Keys:** the knob pushes and keys, the menu keys (they open the menu on the phone) and Default Setup (hold 1 s).
* **Sound:** the tuner, the level meters and Listen, from SOUND's stream (the scope's captures pause while it
  shows).
* Typed numbers with units ("1.25V", "500us", a comma for the point works too), hex values ("0x50") and match
  bytes in hex or text.
* The phone's back gesture closes the open sheet or page before it leaves the remote.
* The phone stays awake: a wake lock where the browser has one; on the scope's plain HTTP a muted video behind
  the controls (Android), or a video with a silent sound track (iPhone, or any phone with Stronger keep-awake in
  Keys, which may pause other apps' music). It goes fullscreen on Android; on an iPhone, Share, Add to Home
  Screen opens it without browser bars.

## What it adds over the factory firmware

The factory firmware advertises 1 GSa/s real-time sampling, a 40 k-point normal record (2 M points
maximum), and edge, pulse, video, slope and alternate triggers. It lists no serial protocol
triggering or decoding. This firmware adds:

* the full 1 M-sample record on **both** channels on every acquisition;
* hardware triggering and decoding for **fifty-two serial protocols**, sequence triggers and trigger on
  error;
* **streaming decode**: protocol traffic decoded continuously, without the gaps between captures,
  and drawn as what it carries;
* zone triggering, eye-diagram and jitter analysis, a waterfall, Bode plots, SOUND, precision
  samples at slow timebases and super-resolution;
* a complete browser interface, a phone remote, sigrok export, and open source you can extend.

## Install, update and remove

**Requirements:** a Siglent SDS1000CML+ (developed and validated on the SDS1102CML+), a USB stick,
the scope on a LAN for the web UI, the phone remote and SCPI, and a browser with WebGL.
Nothing is written to the scope's own flash: the firmware runs from the stick, and its settings are
kept on the stick.

**Install** from a [release](https://github.com/labeth/open-sds1000cml/releases), no build needed:

1. Download `open-sds1000cml-<version>-usb.zip` (and `SHA256SUMS` to check it:
   `sha256sum -c SHA256SUMS --ignore-missing`).
2. Format the stick as **MBR + FAT32**, one primary partition (Windows: Rufus, partition scheme MBR,
   FAT32, as Windows' own tools stop at 32 GB; macOS: Disk Utility, MS-DOS (FAT) with Master Boot
   Record; Linux: GParted, an msdos table with one fat32 partition). A GPT stick is not seen.
3. Extract the zip onto the **root** of the stick: `startup.sh`, `ota/` and `agent-slots/` must be at
   the top, not inside a folder named after the zip.
4. Eject the stick, plug it into the scope and **power-cycle** the scope. The factory firmware runs
   `startup.sh` from the stick at boot; a few seconds later this firmware takes over the LCD and the
   front panel.
5. Open `http://<scope-ip>/` (the phone remote is `/r`). The LCD shows the address; your router's
   DHCP client list has it too. The page is at port 8080 as well; where the scope's port 80 is taken it is
   there only, and the LCD then shows `http://<scope-ip>:8080`.

With the stick in, the scope runs this firmware at every boot; without it, the factory firmware.

**Update:** extract the new release's zip onto the stick the same way, replacing the files, and
power-cycle. Settings stay (they live in `ota/scope-settings.json` on the stick, which the zip does not
contain); `ota/agent.env` is the zip's again, so make any edits to it again. Or update over the
network with `otactl`, the host controller in the release for Linux, macOS and Windows:
`otactl -tcp <scope-ip>:5900 update-app agent-slots/A/app` (the app from a release zip) installs it
into the other of two app slots and goes back to the previous one if the new one fails its health
check.

**Roll back:** `otactl -tcp <scope-ip>:5900 activate A` (or `B`) runs the app in the other slot; after
a zip install both slots hold the same app, so the earlier release's zip is the way back.

**Remove:** take the stick out and power-cycle. The scope boots the factory firmware, unchanged.

**Network:** the web UI (ports 80 and 8080, plain http), SCPI (VXI-11) and the agent's control port (5900) have no
authentication: anyone who can reach the scope can control it, and port 5900 runs commands on it as
root. Use the scope on a trusted network. `OTA_LISTEN=127.0.0.1:5900` in `ota/agent.env` closes port
5900 to the network (updates then go by the stick).

**Version:** the scope's Sys settings tab (the Help key) names it, and `/api/status` has it
(`version`). `otactl version` and `otactl -tcp <scope-ip>:5900 status` name the controller's and the
agent's. Every `otactl` command (status, logs, takeover, updates) is in [`ota/README.md`](ota/README.md).

**Problems:** open an [issue](https://github.com/labeth/open-sds1000cml/issues) with the scope model,
the firmware version, what happened, and the logs from the stick (`ota/logs/agent.log`,
`ota/logs/boot.log`, `ota/logs/firstboot.log`).

## Other SDS1000 models

The firmware supports the SDS1000CML+ (tested on the SDS1102CML+). To help support another model
(an SDS1000DL+ or another population of the same board), use the diagnostics stick,
`open-sds1000cml-<version>-diagnostics.zip` from the release: extract it onto a FAT32 stick, clip
both probes to the scope's 1 kHz probe compensation output, boot the scope with the stick, wait about
half an hour until the screen says DONE, and send the `sds-diag-….tar.gz` it leaves on the stick. It
installs nothing and writes nothing but the stick; its `README.txt` says how to use it and what the
file holds. In one boot, each stage only after checks that the one before found what it expects:

1. **Read-only:** the board's processor, kernel, devices and pin multiplexing, the factory app's
   devices and memory map, the factory firmware files (with the FPGA image and calibration), the
   factory app's settings and its screen.
2. **Active:** which FPGA registers and SPI words the factory firmware writes for each setting,
   while the stick steps the factory app through every V/div, coupling, offset, timebase, trigger and
   acquisition setting; then the settings go back.
3. **Takeover:** the stick stops the factory app and loads a probe image into the FPGA. It then
   tests every part of the board that this firmware uses, and says whether each is fitted:
   - the converters and their clocks;
   - each channel's gain DAC, range relay, AC coupling, bandwidth limit, offset DAC and trigger
     comparator, measured on the 1 kHz square;
   - the sample memory;
   - the panel's keys and key interrupt;
   - the processor's devices;
   - every other FPGA ball, against the SDS1102CML+.

   Then it runs this firmware's app for a minute and a half. The FPGA images last until the power
   goes off.

## Documentation

The engineering model is the documentation: requirements, architecture, behaviour and design
decisions are in [`model/`](model/) (start with `requirements.yml` and `decisions.yml`), composing
open-dso-core's model for the code that lives there. The
behavioural specifications the implementation was written from are in [`specs/`](specs/).

## Layout

| Path | What it is |
|---|---|
| [`app/`](app/README.md) | The board-support package and application (Go, ARMv7): acquisition HAL, LCD and panel adapters, web and SCPI extensions on the shared open-dso-core loop. Embeds the nine FPGA images. |
| [`fpga/`](fpga/README.md) | The FPGA images (Verilog, Cyclone IV EP4CE10): what is common, what each image adds, the shipping bitstreams and the build. |
| [`ota/`](ota/README.md) | The on-device agent and `otactl`: install, launch, health, A/B slots, USB stick builder. |
| `tools/deploy.sh` | Build the app and install it on a scope over the network. |
| `tools/sigrok-oracle/` | A `sigrok-cli` stand-in over libsigrokdecode's decoders, for the decoder cross-checks in CI. |
| [`model/`](model/README.md) | The engineering model (documentation). |
| [`specs/`](specs/README.md) | Behavioural specifications. |
| `docs/` | Release notes and the pictures above. |

## Build, test, deploy

```sh
make test                      # app and ota test suites
make -C app app                # the ARMv7 app with the nine FPGA images embedded
make -C ota dist               # agent + otactl, and the USB stick tree
fpga/sim.sh                    # self-checking RTL testbenches (iverilog)
tools/deploy.sh                # build the app and install it on the scope (DEV=<scope-ip>)
```

Each part's README has the details: [app](app/README.md), [fpga](fpga/README.md) (the image build
with Quartus), [ota](ota/README.md) (the stick and `otactl`). CI (`.github/workflows/ci.yml`) runs
vet and the tests of both modules, golangci-lint (`.golangci.yml`) and govulncheck, the browser and
JS-parity tests with Playwright, the sigrok cross-checks of the decoders, the RTL testbenches and
the images' top-level simulations, the engineering model's validation and the ARMv7 cross-build. A
`v*` tag builds the release (`.github/workflows/release.yml`).
