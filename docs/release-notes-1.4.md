# open-sds1000cml 1.4

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and
validated on the SDS1102CML+. This release samples one channel at 1 GS/s and makes the 1 and 2 keys
switch the channels on and off; otherwise it is [1.3.2](release-notes-1.3.2.md).

> Experimental firmware with no warranty. Read [SAFETY.txt](../SAFETY.txt) before installing.

## What is new since 1.3.2

* **One channel at 1 GS/s.** With one channel on, at a timebase that records every sample (not
  decimated) and the trigger on that channel, the scope routes the channel to both converter
  paths and samples it every nanosecond: twice the rate and twice the record of two channels. Each
  path's factory interleave calibration applies, and the second path's gain, offset and timing are
  matched to the first from the signal itself (the frame's filter note shows the values in use). On
  the bench unit the levels read within 2 % of the two-channel record from 100 mV/div to 2 V/div.
  Two channels on, a trigger on the other channel, a slower timebase, roll, stream or equivalent
  time sample at 500 MS/s as before ([spec 04 §4.1](../specs/04-timebase-and-bands.md)).
* **The 1 and 2 keys switch their channel on and off**, with a notice saying which. The channel's
  settings tab (coupling, probe, offset) is now the V/DIV knob's push, and a second push closes it;
  the push had no job before, as the front end has no fine V/div. Tapping a channel's chip on the
  touch screen opens the tab as before. The phone remote's 1 and 2 keys switch the channels too.
* **Turning a channel off** in the settings, on the web page or over SCPI now frees the scope from
  reading it, which the one-channel mode needs.
* **A trigger on a channel that is off** is kept: before, every capture was dropped as noise and
  NORMAL showed nothing (a fix in [open-dso-core](https://github.com/labeth/open-dso-core)).

## Install, update, remove

As for [1.3](release-notes-1.3.md#install). Use `open-sds1000cml-v1.4.0-usb.zip`; settings carry
over from 1.3 and 1.2.

## Known limitations

As in [1.3](release-notes-1.3.md#known-limitations). In the one-channel mode the fabric's trigger
reads the channel at 500 MS/s, so a pulse or glitch narrower than 2 ns may not trigger it.

## Reporting issues

As in [1.3](release-notes-1.3.md#reporting-issues).

## Licence

MIT (see [LICENSE](../LICENSE)). The binaries contain third-party code under its own licences, listed
in [THIRD_PARTY_LICENSES.txt](../THIRD_PARTY_LICENSES.txt).
