# open-sds1000cml 1.3

Open replacement firmware for the Siglent SDS1000CML+ two-channel oscilloscope, developed and
validated on the SDS1102CML+. It runs from a USB stick in place of the factory application and the
FPGA images that application loads. Nothing is written to the scope's flash: take the stick out,
power-cycle, and the factory firmware is back.

> Experimental firmware with no warranty. It drives the scope's relays, DACs and acquisition bus.
> Read [SAFETY.txt](../SAFETY.txt) before installing.

## What is new since 1.2

* **Built on open-dso-core.** Everything that is not this scope's hardware - the acquisition loop,
  the triggers' placement, the decoders, AUTO, the workspaces and menus, the web page, SCPI - now
  lives in [open-dso-core](https://github.com/labeth/open-dso-core), shared with the other scopes of
  the open-dso family; this repository keeps the board: the FPGA images, the front end, the panel,
  the LCD and the agent. The scope does what 1.2 did, with the same settings file, the same web page
  and the same SCPI. Before this release the whole of it was run against 1.2.2 on the scope: every
  workspace and view, every key and knob, the 171 settings rows, the edge, pulse, slope and video
  triggers against FPGA test signals, AUTO on fourteen buses with their Eye, Stream and Visual views,
  record downloads, the acquisition modes, SOUND, 144 relay settings, SCPI, and a restart with its
  settings.
* **SPECTRUM lists up to 64 peaks.** The peak table's length is a SPECTRUM row (Peaks, 1 to 64;
  eight as before), and the marker's Adjust knob steps from the marker's frequency to the next peak
  either way, one peak a detent.
* **Pulse, slope and video triggers can be chosen at once.** Those triggers run on the qualifier FPGA
  image; with the general image loaded they were refused, and the Type row went back to Edge. A type
  another image runs is now chosen, its image loaded, and the edge trigger paces captures for the
  second the load takes.
* **Trigger levels placed past a probe's ringing.** The pulse, slope and video levels, and a serial
  trigger's thresholds, are placed on the signal's levels as learned from the captures; the spikes a
  probe rings with at each edge stretched those, and a video trigger's sync slice fell into the sync
  tip's noise and lost count of the lines (a line past about 80 came seldom, line 200 never). The
  levels are now learned without the captures' sparse extremes.
* **AUTO in BUS is as quick as in 1.2** (about 3 s for a UART, I2C, SPI or CAN bus on the bench), and
  an SPI bus is named SPI where 1.2 read it as a 9600 Bd UART two times in three. A bus whose
  frame-start trigger runs on another FPGA image (SENT, low-speed USB, MIL-STD-1553) gets that
  trigger once the image has loaded, not an edge or pulse trigger in its place.
* **Smaller fixes:** a spectrum of a record between two powers of two in length is taken of all of
  it (a 2,000-sample screen kept 1,024 samples); autoset finds a 150 MHz tone at a fast timebase; a
  reference stored from the web page reads the volts the live trace does; a settings row that does
  not take a change says why on the LCD and the web page.
* **`tools/sds_calfile.py`** reads and writes the factory calibration file (`calibration.dat`).
* **Go 1.26.12**, for the standard library's security fixes in `net/http` and `mime/multipart`.

## Install

Download `open-sds1000cml-v1.3.0-usb.zip` from the release, format a USB stick as MBR + FAT32 (one
primary partition; a GPT stick is not seen), extract the zip onto the root of the stick so that
`startup.sh`, `ota/` and `agent-slots/` are at the top, plug it into the scope and power-cycle. The
web UI is at `http://<scope-ip>:8080/`; the LCD shows the address. `SHA256SUMS` covers every file of
the release.

With the stick in, the scope runs this firmware at every boot; without it, the factory firmware.

The diagnostics stick (`open-sds1000cml-v1.3.0-diagnostics.zip`) is as in
[1.2.2](release-notes-1.2.2.md).

## Update from 1.2, roll back, remove

* **Update:** extract the 1.3 zip onto the stick, replacing the files, and power-cycle. Settings
  stay: they are kept in `scope-settings.json` on the stick, which 1.3 reads as 1.2 wrote it (and
  1.2 reads as 1.3 writes it). Edits to `ota/agent.env` are replaced by the zip's, so make them
  again. Over the network, `otactl -tcp <scope-ip>:5900 update-app <app>` installs an app into the
  other slot.
* **Roll back:** `otactl -tcp <scope-ip>:5900 activate A` (or `B`), or the 1.2.2 release's zip.
* **Remove:** take the stick out and power-cycle.

`otactl` for Linux, macOS and Windows is part of the release. The version shows on the scope's SYS
settings tab (the Help key), at the end of the web UI's status line and in `/api/status`.

## Known limitations

As in [1.2](release-notes-1.2.md#known-limitations); in short:

* **Hardware:** two channels; only the SDS1102CML+ has been tested. Vertical accuracy has not been
  checked against a calibrated reference.
* **AC and GND coupling** are applied to the samples, not by the input relay.
* **Box and picked decimation** on the packet, frame, line and fast images (no precision filter
  there), with BUS asking for a faster timebase where a bus's shortest feature spans under three
  samples.
* **Serial triggers:** a value stop the trigger cannot match is refused with the reason; the symbol
  trigger has no error token; CAN FD's CRC is not checked; ARINC 429 is untested on a physical bus.
* **Streams:** at the fastest digital stream about one 3 s stream in five hundred reports lost words
  after a long host pause; SWD, MDIO, Maple and SWIM at 1 MHz stream as captures; I2C at 1 MHz loses
  about 0.5 % of its units, counted and shown.
* **SOUND** plays 0.5 to 0.7 s behind the input; its distortion floor is the 8-bit converters'.
* **Roll:** the default Chunked roll shows a signal much faster than a column as a flat line.
* **Converters:** about one FPGA load in a hundred leaves a converter not converting; the scope
  restarts the converters after every load and names one it cannot bring back ("ADC fault").
* **Acquisition worker:** rarely the worker stops answering (once in the 1.3 bench run, during a bus
  search); the agent sees the health signal go stale and restarts the app, back with its settings
  within seconds.
* **SCPI identity:** `*IDN?` answers as the factory firmware does.
* **Network security:** the web UI (8080), SCPI (VXI-11) and the agent's control port (5900) have no
  authentication, and port 5900 runs commands as root. Use the scope on a trusted network only;
  `OTA_LISTEN=127.0.0.1:5900` in `ota/agent.env` closes port 5900 to the network.

## Reporting issues

Open an issue at <https://github.com/labeth/open-sds1000cml/issues> with:

* the scope model and the firmware version (the SYS tab, the web UI's status line, or `version` in
  `/api/status`);
* what you did, what you expected and what happened, with a screenshot (the web UI's PNG export, or
  `SCDP` over SCPI) where it shows the problem;
* the logs from the stick: `ota/logs/agent.log`, `ota/logs/boot.log` and `ota/logs/firstboot.log`.

## Licence

MIT (see [LICENSE](../LICENSE)). The binaries contain third-party code under its own licences, listed
in [THIRD_PARTY_LICENSES.txt](../THIRD_PARTY_LICENSES.txt).
