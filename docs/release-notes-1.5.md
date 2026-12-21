# open-sds1000cml 1.5

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and
validated on the SDS1102CML+. This release adds a calibration of your own over the factory one and
takes the last ripple out of the converter cores; otherwise it is [1.4.1](release-notes-1.4.1.md).

> Experimental firmware with no warranty. Read [SAFETY.txt](../SAFETY.txt) before installing.

## What is new since 1.4.1

* **Your own calibration over the factory one.** `ota/user-cal-cml.json` on the stick holds zero
  trims, offset slopes and gain factors that the firmware applies on top of the factory calibration,
  which it never changes; delete the file to go back to the factory's. The scope measures it itself:
  * **Zero calibration.** Put both probes' tips on their ground clips, then
    `curl -X POST http://<scope-ip>:8080/api/usercal/zero`. It reads every V/div step's zero, and
    how far an offset of three divisions moves the trace, with the offset dithered across a code
    (about 16 minutes, a progress bar on the screen) and ends with a table against the factory. A
    value within twice its measurement's error keeps the factory's. On the bench unit an offset of
    three divisions was 7–9 codes off on 2–200 mV/div and 2–3 codes off from 500 mV/div, and
    afterwards within 0.15; the zero at 2 mV/div went from 3.7 codes off to 0.1.
  * **Gain points.** With a DC voltage you have measured on a meter (a bench supply, a battery),
    `curl -X POST 'http://<scope-ip>:8080/api/usercal/point?ch=both&volts=1.493&comment=supply'`
    adds it as a point at the V/div steps where it covers 1.5 to 3.8 divisions; each step's gain is
    fitted through its points. On the bench unit the factory gains were up to 1.9 % off.

  **[How to calibrate your scope](calibration.md)** goes through it step by step: what you need,
  the order, the voltages to use, reading the tables, and how to undo it. `GET /api/usercal` shows
  the file and `GET /api/usercal/progress` a running job; [spec 10 §10](../specs/10-calibration.md)
  has the format and the routes. The DL+ firmware keeps its
  own file (`user-cal-dl.json`), so a calibration made at one encode clock never lands on the other.
* **The converter cores' gains are corrected.** The five cores differ in gain by 1–2 % as well as in
  offset, which an offset-only correction left as a code's ripple on a square wave's levels. The live
  estimate now fits both, matches a record against the cores' pattern at its own level (two channels
  far from mid-scale, 3.3 V on 1 V/div, went uncorrected with the cores 11 codes apart), and keeps
  the gains it fitted while a trace sits still: a DC level held for a minute and then moved across
  the screen could go out uncorrected until the trace moved back.

## Known limitations

* What is left after the zero calibration across the screen follows the ADC code, the same at every
  V/div step: about ±0.5 code between −3.5 and +3.5 divisions, and up to 1.8 codes low at the top
  edge (+4 divisions). It is the converters' own nonlinearity; a code-linearity table is planned.

## Install, update, remove

As for [1.3](release-notes-1.3.md#install). Use `open-sds1000cml-v1.5.0-usb.zip`; settings carry
over from 1.4, 1.3 and 1.2.
