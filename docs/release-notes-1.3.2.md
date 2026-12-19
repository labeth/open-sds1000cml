# open-sds1000cml 1.3.2

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and
validated on the SDS1102CML+. This release uses more of the unit's own factory calibration and
fixes a safety check in the takeover; otherwise it is [1.3.1](release-notes-1.3.1.md).

> Experimental firmware with no warranty. Read [SAFETY.txt](../SAFETY.txt) before installing.

## What is new since 1.3.1

* **The unit's own gain calibration.** Each scope's factory `calibration.dat` holds a gain trim per
  channel and V/div setting, which the factory FPGA multiplies into the samples. The open FPGA
  cannot, so the firmware now carries each trim into the volts: on the trace, in the measurements,
  in the web page and over SCPI, and in the trigger level. On the bench unit, whose trims reach 5 %,
  the same signal now reads alike within about 2 % on C1 and 3 % on C2 from 50 to 200 mV/div,
  against 6 to 11 % in 1.3.1.
* **The unit's own trigger calibration.** The trigger level's slope and zero come from the
  calibration file's trigger section, each channel its own, instead of one fit measured on the
  bench unit. A file far from that fit is not trusted and the fit is used, as before.
* **The serial number** in `*IDN?` and the scope's identity comes from the calibration file.
* **A forced takeover still checks the board.** Forcing a takeover (for a factory app that no
  longer answers) skipped the FPGA's identity check too; it no longer does, so a stick booted in a
  different model (an SDS1000DL+) is refused instead of loading this board's FPGA images.
* **Shared-core fixes** from [open-dso-core](https://github.com/labeth/open-dso-core): a frame's
  traces are placed by channel even when a board reads only some channels, and a bus search's
  deeper capture is asked for only as deep as the timebase allows.

The parts of the calibration file the open firmware does not use (the converter offsets, which it
measures live; the external trigger; the factory FPGA's timing tables) are listed with the reason
in `specs/10-calibration.md`. The start-up log names what was taken from the file.

## Install, update, remove

As for [1.3](release-notes-1.3.md#install). Use `open-sds1000cml-v1.3.2-usb.zip`; settings carry
over from 1.3 and 1.2.

## Known limitations

As in [1.3](release-notes-1.3.md#known-limitations).

## Reporting issues

As in [1.3](release-notes-1.3.md#reporting-issues).

## Licence

MIT (see [LICENSE](../LICENSE)). The binaries contain third-party code under its own licences, listed
in [THIRD_PARTY_LICENSES.txt](../THIRD_PARTY_LICENSES.txt).
