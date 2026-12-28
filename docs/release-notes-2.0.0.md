# open-sds1000cml 2.0.0

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and validated on the SDS1102CML+.
This release has a new user interface on the scope, in the browser and on the phone, and many corrections to triggering,
measurements, decoding and memory use.

> Experimental firmware with no warranty. Read [SAFETY.txt](../SAFETY.txt) before installing.

## The interface is new

The five workspaces on F1 to F5 (SCOPE, BUS, SPECTRUM, MEASURE, COMPARE), the browser page with SOUND and the phone remote are still
there. What they look like and how they are operated has been made anew:

* **One frame for every view:** state, readings and trigger at the top, what the knobs do at the bottom, small text, more room for
  the traces.
* **Views from a list:** F2 or F3 pressed again lists the views of BUS and SPECTRUM on F1 to F4, instead of stepping to the next.
* **Settings sheets in tabs** (MENU and the printed keys), with every choice written out, a live preview and help.
* **DISPLAY** gives the plot the whole screen.
* **Knob pushes:** Horizontal Position always moves the trigger, and its push centres it. The second jobs it had in 1.x are gone;
  Adjust and its push do what the bottom line says.
* **Looks:** five colour schemes, four modes, colour-blind traces and five typefaces. The page and the phone follow the scope.

**The old interface is gone.** There is no switch back to it, and some keys do something else than in 1.x. Stay with 1.5.1 if you need
the old one. Settings, saved setups and your own calibration are kept. Settings and setups of 1.5.1 are converted as they are read: the
trigger stays where it was, and on an inverted channel it still triggers on the same edge, which the menu now names as the screen shows
it. Not taken over: the cursors' places on the screen (they come back at their times and volts). Going back to 1.5.1, check the
trigger slope if a channel is inverted.

## Do this once after the update

For those who made their own calibration with an earlier version (`ota/user-cal-cml.json`). It is still used, as it is:

* **Repeat the zero calibration.** At 2 and 5 mV/div the zero measured by earlier versions is off, by up to 0.1 division at 2 mV/div,
  and stays so until it is measured again. [How to calibrate your scope](calibration.md) says how.
* **A gain measured at 2, 5 or 10 mV/div now serves all three**, which are one range of the scope's input.

## The address is shorter

* **Open `http://<scope-ip>`**, without a port. The scope's top line shows the address in full, `http://` included, in every workspace.
  `http://<scope-ip>:8080` still works, and the phone remote is still at `/r`. If something else on the scope uses port 80, the page is at
  8080 only, and the top line then says so.
* The connection is plain http, and there is **no password**: anyone who can reach the scope can control it. Use it on a trusted network
  only.

## What else is better

* **Modes.** Average, enhanced resolution and precision work within fixed memory, and a mode is shown only as what is recorded. Peak detect
  works at 500 us/div and slower with an edge trigger (except with trigger mode Normal at 20 and 50 ms/div; see Known limitations), and says
  where it cannot be had. In roll it now shows a fast signal's extremes.
* **Trigger.** The edge trigger fires at the level that is set; it was up to a quarter of a division off. With AC coupling, NORMAL and
  SINGLE keep triggering after a change.
* **2 and 5 mV/div** show the signal at its true size. A session saved with an earlier version at these ranges reads too small: 5 times
  at 2 mV/div, 2 times at 5 mV/div.
* **Measurements.** A clipped or cut signal is marked with > or < instead of a wrong number. Mean and RMS come from the samples. After a
  change of setting the readings are blank until a capture at the new setting is there.
* **Inverted channels.** Trigger level, slope, cursors, X-Y and math follow what the screen shows.
* **AUTO** works from any time/div, finds the bus and its settings, and any key ends it.
* **Default Setup and super-resolution.** Default Setup now also clears zones drawn for the zone trigger. Turning super-resolution off or
  pressing Default Setup clears its gate numbers and frees its memory.
* **The packet list follows the capture.** Its rows are the packets of the capture on the screen, the same ones in the same order as under the
  trace, and they change with each new capture. Stop the scope to read a list at rest.
* **Buses.** More correct decoding for CAN FD, SWD, USB PD, SENT, I2C, infrared remotes and LED strips. Streams run until they are
  stopped, count what they lost, and say why when they cannot start.
* **Stability.** Fixed memory limits; short of memory, the scope refuses with a reason and goes on. A lost acquisition process or FPGA
  image is loaded again. Restarted or switched off during AUTO, the scope comes back on your settings, not on those AUTO was trying.
* **SCPI.** Settings that cannot be applied are refused instead of accepted silently. `PAVA?` answers `****` for a value it cannot know.
* **Updates.** The agent accepts only this scope's programs, never overwrites the only good version, and one update at a time. The boot
  script tries the other agent when one does not start. An agent that cannot open its network port falls back to port 5900. An
  update is on the stick when it is reported as done.

## What changed for scripts

* `PAVA?` and `MEAD?` wait for a capture at the present setting, up to a second, and may answer `****`.
* `TRSE` and `ACQW` refuse values they used to take without effect. A unit of amperes, a deskew and a probe factor below 1 are refused.
* Equivalent-time sampling is gone from all menus: this scope has none.
* `otactl update-app` is refused during the first 30 s after an update or a change of slot.

## Bus auto-detect

Auto-detect (the row in BUS, or the AUTO key in BUS) names the bus on the inputs and sets up its decoder.

Named right every time in our tests on an SDS1000CML+:

* UART at four rates, and at 1200 baud
* I2C, with pauses and with messages back to back
* SPI at 200 kHz and 1 MHz
* CAN, FlexRay, Manchester, MIL-STD-1553, SENT, USB low speed, DMX512, MDIO
* Infrared NEC remotes

Unrelated square waves, or a clock alone, are named as no bus. In 250 test presses, auto-detect gave no wrong name.

Known limits of auto-detect:

* Morse is not recognised, although the 1.5.1 README said it was.
* A stepper driver (STEP and DIR) gets no name. Choose Stepper by hand.
* MIDI is sometimes missed: "no bus found". Press again, or choose MIDI by hand.
* A bus that sends only about once a second or less is found only by chance while the trigger is in Auto. Set the
  trigger to Normal on one of its lines, at a level between its low and high, at 20 ms/div or faster, then use the
  Auto-detect row; press again if nothing is found. The AUTO key misses such a bus more often than not; use the row.
* For lines at rest no bus is named; it does not mean that nothing is connected.
* A search takes from about a second to about 15 seconds. A slow or seldom bus takes longest, with the AUTO key up
  to about half a minute.
* SPI without a pause in its clock can be named with its mode not determined; the screen says so. Check the mode.

## Probe response in user calibration

The web page's super-resolution bandwidth compensation now uses each channel's own measured probe response,
stored in `ota/user-cal-cml.json` alongside zero, offset and gain. Without a measured table for a channel,
the compensation row is not offered.

* Feed a clean, fast-edged square wave of about 1 MHz to a channel and start the measurement from the
  page's super-resolution pane (**Measure**) or with `POST /api/usercal/response?ch=1` (`ch=2` for CH2).
* The scope takes one-channel full-rate records, computes the chain's magnitude response from the square's
  odd harmonics up to 200 MHz, stores the table for that channel in the user calibration file and publishes
  it to the page, which compensates each channel's stack with its own table.
* Each table belongs to that probe, its ground lead and that channel, and a ringing source is measured as
  part of the chain. See [How to calibrate your scope](calibration.md) for the procedure.
* On the SDS1102CML+ this firmware is developed on, with its x10 passive probe and ground lead, the chain
  measured flat to 10 MHz, +3.9 dB at 52 MHz and -3 dB at 72 MHz; a 50 MHz 3.3 V square wave stacked to
  32 GS/s went from a 5.8 V peak-to-peak sine to 3.8 V peak to peak with a flat top and bottom (200 MHz
  target).

## Known limitations

Those of auto-detect are above.

* **In slow roll (Auto trigger, 10 ms/div and slower) with Normal acquisition, the trace is an average**: a fast signal shrinks or shows
  as a flat line and its readings are wrong, as in 1.5.1. Nothing on the screen says so, and a stopped roll keeps the flat line. Choose
  Peak detect or Roll: Stream to see its extremes. Slow records with trigger mode Normal (no roll) also read low for a fast signal.
* **Peak detect with trigger mode Normal at 20 and 50 ms/div** takes no capture and shows "No edge crosses the level: set it inside the
  signal" even though the signal crosses it. Use trigger mode Auto, Normal acquisition, or a faster time/div.
* A FlexRay stream at 10 Mb/s loses about 40 units in a million.
* Average and enhanced resolution use a coarser record above 5 us/div; the header shows the bandwidth that is left.
* Pulse, video and serial triggers may fire a few tenths of a division off the level. [not checked]
* Within a tenth of a division of a square's top or bottom the trigger may follow its overshoot.
* The frequency shown while running can be about 0.1 % high at some time/div settings. [not checked]
* After a V/div change made by a script, the page may show the old readings for a moment. [not checked]
* With little memory left, long records, streams or a second page can be refused.
* If an app that has been running well starts to fail later, the scope keeps restarting it and does not go back to the other version by
  itself: `otactl activate` does.
* Tested on one SDS1102CML+ only.

## Install, update, remove

New: as in the [README](../README.md#install-update-and-remove), with `open-sds1000cml-v2.0.0-usb.zip`.

From 1.x: unpack the zip over the stick and power-cycle; this also brings the new boot script. Or over the network, from the unpacked zip:
`otactl -tcp <scope-ip>:5900 update-app agent-slots/A/app`, and when that runs well
`otactl -tcp <scope-ip>:5900 update-agent ota/agent.A`.

* **Your own `ota/agent.env`:** the zip overwrites it with the default one. If you changed it (port, NATS, take-over), keep a copy and put it
  back after unpacking. The network update leaves it alone.
* **Going back to 1.x:** after the network update the scope keeps 1.x in the other app slot, and `otactl activate A` (or `B`) goes back. The
  zip replaces both slots: to go back then, unpack the 1.5.1 zip over the stick.

## Open marks

* **What else is better — 2 and 5 mV/div:** 2 and 5 mV/div show the signal at its true size. A session saved with an earlier version at these ranges reads too small: 5 times at 2 mV/div, 2 times at 5 mV/div.
* **Known limitations:** Pulse, video and serial triggers may fire a few tenths of a division off the level.
* **Known limitations:** The frequency shown while running can be about 0.1 % high at some time/div settings.
* **Known limitations:** After a V/div change made by a script, the page may show the old readings for a moment.
