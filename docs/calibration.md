# Calibrating your SDS1000CML+

The factory calibration of every scope is in the vendor's calibration file, and this firmware uses
all of it. You can add a calibration of your own on top of it, measured on your own scope: it
corrects each V/div step's **zero** (where 0 V sits), its **offset** (how far the position knob's
offset really moves the trace) and its **gain** (how many volts a division really is). The factory
file is never changed; yours is a separate file you can delete at any time.

On the SDS1102CML+ the project is developed on, the factory values were:

* **zero:** up to 3.7 ADC codes off (a code is 1/25 of a division), afterwards within 0.15;
* **offset:** 7–9 codes off at three divisions of offset on 2–200 mV/div, 2–3 codes off from
  500 mV/div, afterwards within 0.15;
* **gain:** up to 1.9 % off, afterwards as good as the meter you measured with.

The file is `ota/user-cal-cml.json` on the stick. The DL+ firmware uses its own file, so one stick never mixes the two scopes' calibrations.

## What you need

* The two probes that came with the scope (or any probes), **switched to 1x**. The jobs set the
  scope's probe menu to 1x themselves and put your settings back when they finish, but the switch
  on the probe itself is yours to set.
* For the gain: a steady DC voltage (a bench supply or a battery) and a multimeter better than
  0.1 % on DC (most 4½-digit meters are). The scope reads to about 0.05 % after averaging, so the
  meter sets how good the gain gets.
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

Running the zero job again replaces the zeros and offsets from before and keeps the gain points.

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

## Check it

* `curl http://<scope-ip>:8080/api/usercal` shows what is in use: the zeros, the offset scales, the
  gain factors and every point with its comment.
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
* When a release's notes say so. A change to the converters' clock would be one.

## What it does not fix

Between −3.5 and +3.5 divisions the remaining error is about half a code, and up to two codes at
the very top edge of the screen. It follows the ADC's code, the same at every V/div step: the
converters' own nonlinearity, which no zero, offset or gain can take out. Keep what you measure
inside the screen and away from its edges for the best accuracy.

The details (the file format, every route, how each value is measured) are in
[spec 10 §10](../specs/10-calibration.md).
