# Calibrating your SDS1000CML+

The factory calibration of every scope is in the vendor's calibration file, and this firmware uses
all of it. You can add a calibration of your own on top of it, measured on your own scope: it
corrects each V/div step's **zero** (where 0 V sits), its **offset** (how far the position knob's
offset really moves the trace) and its **gain** (how many volts a division really is), and it can
also store each channel's **probe frequency response** (used by the web page's super-resolution
bandwidth compensation). The factory file is never changed; yours is a separate file you can delete
at any time.

On the SDS1102CML+ the project is developed on, the factory values were:

* **zero:** up to 3.7 ADC codes off (a code is 1/25 of a division), afterwards within 0.15;
* **offset:** 7–9 codes off at three divisions of offset on 2–200 mV/div, 2–3 codes off from
  500 mV/div, afterwards within 0.15;
* **gain:** up to 1.9 % off, afterwards as good as the meter you measured with.

The file is `ota/user-cal-cml.json` on the stick. The DL+ firmware uses its own file, so one stick never mixes the two scopes' calibrations.

## What you need

* For zero, offset and gain: the two probes that came with the scope (or any probes), **switched to
  1x**. Those jobs set the scope's probe menu to 1x themselves and put your settings back when they
  finish, but the switch on the probe itself is yours to set. (For the optional probe response
  measurement below, use the probe at the attenuation setting — usually 10x — you want to measure.)
* For the gain: a steady DC voltage (a bench supply or a battery) and a multimeter better than
  0.1 % on DC (most 4½-digit meters are). The scope reads to about 0.05 % after averaging, so the
  meter sets how good the gain gets.
* For the probe frequency response (optional): a clean, fast-edged square wave around 1 MHz (50 %
  duty cycle) with a short ground connection.
* A computer on the same network, with `curl` (Linux and macOS have it; on Windows type `curl.exe`
  in PowerShell, not `curl`). The scope's address is at the top of its screen; below it is written
  `<scope-ip>`.

## Before you start

1. **Back up what you have.** If the stick already holds `ota/user-cal-cml.json`, copy it somewhere safe (with
   the scope off), or save it over the network:
   `curl -s http://<scope-ip>:8080/api/usercal > my-calibration-backup.json`
2. **Let the scope warm up for 30 minutes** with this firmware running. A cold front end drifts
   while it warms; calibrate it at the temperature you will use it at.
3. Do nothing else with the scope while a job runs: don't turn the knobs, change settings or open
   the remote page's controls. The screen shows a progress bar and what is being measured.

## Step 1: zero and offset (about 16 minutes)

1. Clip each probe's **tip onto its own ground clip**, so both inputs see exactly 0 V. (A BNC
   shorting cap or a 50 Ω terminator on the input works too.) Don't leave an input open: an open
   input floats a little on its own bias current, enough to be a code or more off on the most
   sensitive steps.
2. Start it:

   ```
   curl -X POST http://<scope-ip>:8080/api/usercal/zero
   ```

   The command waits until the job is done and prints the result; the scope's screen shows the
   same table for a minute. It measures all 12 V/div steps, 2 mV/div to 10 V/div, both channels:
   at each, the zero with the offset at 0, and the offset at +3 and −3 divisions. Each reading is
   averaged over small offset steps across one code (32 at 0, 16 at ±3 divisions), so it resolves
   well below a code.
3. Read the table. For each step and channel it shows the error before (factory) and after (new),
   in ADC codes:

   ```
               zero CH1     zero CH2     offset 3 div CH1 offset 3 div CH2
   2 mV/div    0.68 > 0.09   3.71 > 0.08    +6.80 > 0.08      +9.21 > 0.15
   5 mV/div    0.01 > 0.01k  1.46 > 0.03    +8.00 > 0.03      +8.86 > 0.04
   ```

   *new* is the measurement's own uncertainty. A **k** means the factory value was already within
   it and was kept.

If it stops with "is the input shorted to ground? Nothing was changed", an input did not read
close to 0 V or was noisy: check the clips and run it again. A stopped job changes nothing.

Running the zero job again replaces the zeros and offsets from before and keeps the gain points and
probe responses.

## Step 2: gain points (a minute or two each)

A gain point is a DC voltage you have measured with your meter, read by the scope at every V/div
step where it covers between 1.5 and 3.8 divisions. Each step's gain is fitted through all its
points, so more points make it better, and a point at about three divisions is the best one.

1. Connect both probes to the source: tips on +, ground clips on −. Connect the meter to the same
   two points, at the probe tips, and set the source to a voltage from the table below.
2. Read the meter and give the scope what it shows, in volts (here 1.493 V, measured on a bench
   supply):

   ```
   curl -X POST 'http://<scope-ip>:8080/api/usercal/point?ch=both&volts=1.493&comment=bench+supply'
   ```

   `ch=1` or `ch=2` measures one channel only. The comment is kept with the point in the file.
3. The result shows, for each step the voltage covered, what the factory calibration read, its
   error in %, and the step's gain factor now. Then set the next voltage and repeat.

Voltages that put about three divisions on each step:

| V/div    | aim for | accepted (1.5–3.8 div) |
|----------|---------|------------------------|
| 10 V     | 30 V    | 15–38 V                |
| 5 V      | 15 V    | 7.5–19 V               |
| 2 V      | 6 V     | 3–7.6 V                |
| 1 V      | 3 V     | 1.5–3.8 V              |
| 500 mV   | 1.5 V   | 0.75–1.9 V             |
| 200 mV   | 600 mV  | 300–760 mV             |
| 100 mV   | 300 mV  | 150–380 mV             |
| 50 mV    | 150 mV  | 75–190 mV              |
| 20 mV    | 60 mV   | 30–76 mV               |
| 10 mV    | 30 mV   | 15–38 mV               |

A voltage that falls in two rows (3.3 V: 1 V/div and 2 V/div) is a point on both. On the bench these
eight voltages from a bench supply covered 50 mV/div to 10 V/div: 0.157, 0.298, 0.601, 1.493, 3.298,
5.987, 15.03 and 30.07 V. Below 75 mV most supplies are not steady enough; a resistor divider from a
battery, measured at the probe tips, gives the small steps: from a 1.5 V cell, 1 kΩ over 22 Ω makes
about 32 mV (10 mV/div) and 1 kΩ over 47 Ω about 67 mV (20 mV/div). The 2 and
5 mV/div steps use the 10 mV/div step's analog path.

A point is refused if the source is not steady DC, if no step fits the voltage, or if it reads
more than 20 % off the factory reading (usually a probe switched to 10x or a mistyped voltage).

## Step 3: probe frequency response (optional)

Super-resolution **BW comp** in the web UI can flatten the high-frequency roll-off and peaking of
your front end and probe, but only after you measure that channel's response. Without a measured
table, BW comp stays hidden (the panel shows a **Measure** button instead) and the channel is left
uncompensated. This step is independent of steps 1 and 2 and can be run on CH1, CH2, or both.

### What to connect

* A **clean, fast-edged square wave of about 1 MHz** (the procedure accepts 0.4–6 MHz; 1 MHz puts
  odd harmonics every 2 MHz across the band) with **50 % duty cycle** (the 2nd and 4th harmonics
  must stay at or below 5 % of the fundamental). The scope's own 1 kHz probe-compensation output is
  far too slow; use a fast logic clock, oscillator or pulse generator with sub-nanosecond to ~1 ns
  edges.
* Keep the **ground connection as short as possible** (a probe ground spring if you have one, or
  the short ground lead you will actually measure with).
* Set the probe switch and the scope's **Probe** menu (for example 10x) to match what you are
  measuring, and adjust **V/div** and **offset** beforehand so the square covers **at least 2
  divisions** peak-to-peak (4–6 divisions centred on screen gives the best high-frequency SNR) and
  **does not clip** at the top or bottom of the screen.

> **Source quality matters:** the procedure assumes an ideal square wave whose odd harmonics fall
> as 1/*m*. Any ringing, overshoot or slow edge on the source itself is measured as part of the
> scope-and-probe chain, so BW comp would later try to cancel the source's flaws on other signals.

### What it does

Start it from the web page's **Super-res** panel (**Measure** / **Measure again**), or from the
command line for channel 1 (`ch=2` for channel 2):

```
curl -X POST 'http://<scope-ip>:8080/api/usercal/response?ch=1&comment=10x+ground+spring'
```

The optional `comment` is saved with the table.

While the job runs, it saves your settings, switches the measured channel **On** and the **other
channel Off** (so the scope runs at its full 1 GS/s sample rate), sets **Normal** acquisition,
**Edge** rising trigger on that channel in **Auto** mode, and **5 µs/div** (keeping your V/div,
offset, coupling and probe setting). After a short settle it takes 60 full-rate raw records,
measures the odd harmonics against the noise floor between them, resamples the normalized
magnitude response onto a 4 MHz grid from 0 Hz up to at most 200 MHz (stopping where the harmonics
drop below 4× the noise floor), finds the first −3 dB frequency, and restores all of your settings.
The screen and `GET /api/usercal/progress` show progress and the summary when done. On the
SDS1102CML+ the project is developed on, a 10x passive probe with its ground lead measured flat to
10 MHz, +4.0 dB at 52 MHz and −3 dB at 73 MHz.

If the signal clips, is not at the full sample rate, has no steady square in 0.4–6 MHz, is smaller
than 2 divisions, is not close to 50 % duty, or does not have enough high-frequency level for at
least 8 grid points (0–28 MHz), the job stops with HTTP 409 and changes nothing (and still restores
your settings).

### What it stores and what it belongs to

The measurement adds (or replaces) one entry for that channel under `"response"` in
`ota/user-cal-cml.json`, keeping your zeros, offsets, gain points and the other channel's response:

* `ch` (1 or 2) and `probe` (the probe factor set on the channel);
* `df_hz` (grid spacing, 4 MHz) and `h` (normalized magnitude response `|H(k·df_hz)|`, starting at
  `1` at DC, 8 to 64 points);
* `f3_hz` (first −3 dB frequency, or `0` if the table stays above −3 dB) and `source_hz` (measured
  fundamental frequency);
* `comment` (if given).

The scope publishes the stored tables in `GET /api/caps` (`vertical.chain` and
`vertical.chain_f3_hz`) immediately, without a restart, so an open web page picks them up right
away.

**Each table belongs to that exact probe, its attenuation switch, its ground lead and that
channel.** Switching probes, flipping between 1x and 10x, changing between a ground spring and a
long ground clip, or moving the probe to the other channel changes the response — run the
measurement again when any of those change.

### Removing a probe response

* **Remove the entire user calibration** (zeros, offsets, gain points and probe responses):
  `curl -X DELETE http://<scope-ip>:8080/api/usercal` (or delete `ota/user-cal-cml.json` from the
  stick).
* **Remove only the probe response (or one channel's response) while keeping zeros and gain
  points:** save `curl -s http://<scope-ip>:8080/api/usercal`, extract its `user_cal` object,
  delete `"response"` (or the single channel's entry inside it), and upload it back with
  `curl -X PUT --data-binary @my-calibration.json http://<scope-ip>:8080/api/usercal`. The
  capabilities update immediately and BW comp hides again if no channel table remains.

## Check it

* `curl http://<scope-ip>:8080/api/usercal` shows what is in use: the zeros, the offset scales, the
  gain factors, every point with its comment, and any measured probe responses.
* `curl http://<scope-ip>:8080/api/status` reports `"cal_source": "file + user-cal-cml.json"` while yours is in
  use (just `"file"` without it).
* Measure one of your voltages again with the Mean measurement at the step it was taken on: it
  should read what your meter says, within the meter's accuracy and about a tenth of a code.

## Undo, restore, start over

* **Go back to the factory calibration:** `curl -X DELETE http://<scope-ip>:8080/api/usercal`, or
  delete `ota/user-cal-cml.json` from the stick.
* **Restore a backup:** the backup's `user_cal` part is the file; copy it back to `ota/user-cal-cml.json` on
  the stick, or send it with `curl -X PUT --data-binary @my-calibration.json http://<scope-ip>:8080/api/usercal`.
  A file with anything wrong in it is refused whole and the factory calibration stays in use.
* **Start over:** delete it, then step 1, then step 2.

## When to calibrate again

* After the scope has moved to a very different room temperature, or every few months.
* For the probe response: whenever you switch probes, change 1x/10x, swap the ground lead for a
  ground spring (or vice versa), or move the probe to the other channel.
* When a release's notes say so. A change to the converters' clock would be one.

## What it does not fix

Between −3.5 and +3.5 divisions the remaining error is about half a code, and up to two codes at
the very top edge of the screen. It follows the ADC's code, the same at every V/div step: the
converters' own nonlinearity, which no zero, offset or gain can take out. Keep what you measure
inside the screen and away from its edges for the best accuracy.

The details (the file format, every route, how each value is measured) are in
[spec 10 §10](../specs/10-calibration.md).
