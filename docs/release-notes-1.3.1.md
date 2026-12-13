# open-sds1000cml 1.3.1

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and
validated on the SDS1102CML+. This release fixes one slowdown in [1.3](release-notes-1.3.md).

> Experimental firmware with no warranty. Read [SAFETY.txt](../SAFETY.txt) before installing.

## What is new since 1.3

* **SPECTRUM as fast as in 1.2.** From 100 µs/div to 5 ms/div, 1.3 recorded the whole capture
  memory for each spectrum where the transform reads a screen of 16,384 samples, and drew about
  3 spectra a second where 1.2 drew 9. It records that screen again: 8 to 10 a second on the bench,
  in the spectrum and spectrogram views alike. The other workspaces were not affected.

## Install, update, remove

As for [1.3](release-notes-1.3.md#install). Use `open-sds1000cml-v1.3.1-usb.zip`; settings carry
over from 1.3 and 1.2.

## Known limitations

As in [1.3](release-notes-1.3.md#known-limitations).

## Reporting issues

As in [1.3](release-notes-1.3.md#reporting-issues).

## Licence

MIT (see [LICENSE](../LICENSE)). The binaries contain third-party code under its own licences, listed
in [THIRD_PARTY_LICENSES.txt](../THIRD_PARTY_LICENSES.txt).
