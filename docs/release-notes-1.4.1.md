# open-sds1000cml 1.4.1

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and
validated on the SDS1102CML+. This release fixes the one-channel mode's levels at slower timebases
and moves the trigger to the channel left on; otherwise it is [1.4](release-notes-1.4.md).

> Experimental firmware with no warranty. Read [SAFETY.txt](../SAFETY.txt) before installing.

## What is new since 1.4

* **One channel reads true levels at every timebase.** From about 2 µs/div the one-channel mode is
  drawn from the peak-detect readout, which took its extremes over both converter paths uncorrected:
  one channel alone read its levels up to 0.28 V off at 1 V/div. Each path's extremes now lose its
  converters' offsets and are matched to the other path first; on the bench unit one channel reads
  the two-channel levels within two codes from 2 µs/div to 100 µs/div.
* **The trigger follows the channel left on.** Switching off the channel an edge, pulse, slope,
  video, window, interval, dropout or runt trigger watches moves the trigger to the other channel,
  its level and settings kept, so one channel left on runs at 1 GS/s without changing the trigger by
  hand. It applies however the channel is switched off (the 1 and 2 keys, the settings, the web page,
  SCPI); the key's notice says where the trigger went ("CH2 off, trigger on C1"). A trigger set on a
  channel that is already off, the last channel switched off, and bus, pattern and two-input
  triggers keep their source. (A change in [open-dso-core](https://github.com/labeth/open-dso-core).)
* **The gain match's starting value** before the scope has measured it is 1.0, this unit's measured
  ratio, instead of 1.018.

## Install, update, remove

As for [1.3](release-notes-1.3.md#install). Use `open-sds1000cml-v1.4.1-usb.zip`; settings carry
over from 1.3 and 1.2.

## Known limitations

As in [1.4](release-notes-1.4.md#known-limitations).

## Reporting issues

As in [1.3](release-notes-1.3.md#reporting-issues).

## Licence

MIT (see [LICENSE](../LICENSE)). The binaries contain third-party code under its own licences, listed
in [THIRD_PARTY_LICENSES.txt](../THIRD_PARTY_LICENSES.txt).
