# open-sds1000cml 1.5.1

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and
validated on the SDS1102CML+. This release brings back the 1 kHz probe-compensation square on the
boards whose FPGA makes it; otherwise it is [1.5](release-notes-1.5.md).

> Experimental firmware with no warranty. Read [SAFETY.txt](../SAFETY.txt) before installing.

## What is new since 1.5

* **The probe-compensation square is back on the newer boards.** On some boards (the SDS1152CML+,
  and the SDS1000DL+) the 1 kHz square on the probe-comp terminal comes from the FPGA, on ball A11,
  and the open FPGA images held that ball high, so the terminal stayed flat. Every acquisition
  image now drives A11 with a 1 kHz square at 50 %, divided from the board's 100 MHz reference, as
  the factory image does. On the SDS1102CML+ the terminal has a source of its own and nothing
  changes. Thanks to wuwbobo, who found the square on A11 by boundary scan on a DL+, and to
  Stabelgapler, who reported the flat terminal on an SDS1152CML+
  ([issue #2](https://github.com/labeth/open-sds1000cml/issues/2)).

## Install, update, remove

As for [1.3](release-notes-1.3.md#install). Use `open-sds1000cml-v1.5.1-usb.zip`; settings and your
own calibration (`ota/user-cal-cml.json`) carry over from 1.5.
