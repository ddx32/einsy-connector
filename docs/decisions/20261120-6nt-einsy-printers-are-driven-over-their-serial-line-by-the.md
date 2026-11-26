---
title: "ADR-20261120-6nt: Einsy printers are driven over their serial line by the server"
description: "The MK2.5, MK2.5S, MK3 and MK3S are reached through the einsy driver, which speaks PrusaLink's serial protocol from this server, one endpoint for each printer, so no PrusaLink runs between them."
date: 2026-11-20
status: proposed
supersedes: []
amends: []
tags:
  - adr
  - connector
  - einsy
---
# ADR-20261120-6nt: Einsy printers are driven over their serial line by the server

<!-- nav:related -->
> [!NOTE]
> Index: [decisions](README.md)

A printer with an Einsy board has no network of its own. Until now it reached
this server through PrusaLink on a Raspberry Pi, which needs a PrusaLink
release that speaks `/p/ws` (ADR-20261118-zgw). This server runs on that Pi
just as well, so it can speak to the board itself.

## rules

1. The einsy driver is an outbound driver in the module `extensions/einsy`,
   which ADR-20261123-sat runs outside the binary. One endpoint is one
   printer, and its address is the serial device: `/dev/serial/by-id/...`
   for USB, `/dev/ttyAMA0` for the Pi header. Several
   printers are several endpoints, and no udev rule is written for them.
2. The wire is PrusaLink's, byte for byte. That is 115200 baud 8N1 with one
   instruction in flight, and `N<n> <gcode> *<xor>` for a print. A `Resend:`
   is served from 100 lines of history, and `M400` goes before `M110`. A 25
   second stall sends the lost line again, and a third stall ends the session.
   The patterns, the constants and the state rules are PrusaLink's, and each
   Go file names the PrusaLink file it comes from.
3. Where PrusaLink is wrong on the hardware, the driver differs and this
   record lists it:
   - the port is read with VMIN 1, because Go's poller reads before it waits,
     and with PrusaLink's VMIN 0 an empty read is end of file
   - the Pi header is recognised with or without the serdev levels a newer
     kernel puts in its sysfs path. PrusaLink's pattern misses
     `.../3f201000.serial/3f201000.serial:0/3f201000.serial:0.0/tty/ttyAMA0`
     on a Pi Zero 2 W, waits eight seconds for a reset that never happens, and
     resets that printer with DTR instead of its reset pin
   - a stopped print also sends `M104 S0` and `M140 S0`. On an MK3S a stop
     that lands while the printer waits on `M190` leaves both heaters at
     their targets
   - pause, resume and stop count a state the printer passed through, not only
     the state it is in when the waiter looks
   - a power panic recovery sends the gcode the printer stopped on once. It
     is the last line of the refilled history, and the printer asks for it
     with `Resend:` on resume. PrusaLink also sends it as the next line, so
     the printer extrudes once more at a standstill
4. A PrusaLink quirk that only changes what the log says is kept, so a
   transcript from either reads the same. `Resend:` is read without the short
   `rs` form. A resend reaching back the whole history is refused. A
   mandatory capture refuses an `ok` meant for an earlier line.
5. The driver ships no capability profile. Its baseline is what the MK3
   firmware runs, so the PrusaLink profiles of ADR-20261118-zgw never apply to
   it, and a host reads no firmware version to choose verbs.
6. A file prints from the printer's folder under the driver's `spool` option,
   sent line by line. The module's process has to stay up for the length of a
   print.
7. The printer's SD card is the read-only storage `sd`. It is listed with
   `M20 LT` by long names and printed with `M23` by the short name, as
   PrusaLink does. The listing is read again only while the printer is idle.
8. A print from the spool writes PrusaLink's power panic file beside the
   spool when its line numbers start. After `INT4` the stream stops, the file
   stays, and the port closes for ten seconds. The printer asks for the host
   on every `M79` while it waits, and the driver then resumes the file after
   the line the printer's EEPROM names.

## enforcement

`extensions/einsy/einsy/testdata/mk3s-ttyAMA0-petg.txt` is the serial log of
an MK3S on the Pi header, recorded from PrusaLink. It covers an idle minute, a
PETG print with a pause, and a stop while heating. `TestTheRecordedMK3STranscriptReads`
reads it through the driver's handlers. The queue tests hold the bytes of a
numbered line to what PrusaLink writes. They run a resend, a refused resend
and three stalls against a simulated printer, which checks numbers and
checksums as the firmware does.

## rejected

| option | why not |
|---|---|
| keep PrusaLink between the printer and this server | a second program on the Pi, a release that does not exist yet, and one instance for each printer |
| a driver in the binary | the team does not want every install to carry a driver few of them use, so ADR-20261123-sat runs it as a module |
| copy each file to the printer's SD card and print it from there | `M28` at 115200 baud takes minutes for a small print |
| a serial library | termios and the GPIO character device are a few ioctls on `golang.org/x/sys`, which every build already links |
