# einsy

> **Unofficial personal project.** This driver is written and maintained by
> Filip Růžička in a private capacity. It is not made, endorsed, supported or
> reviewed by Prusa Research a.s. Do not contact Prusa Research support about
> it; open an issue here instead. "Prusa", "Original Prusa", "PrusaLink" and
> "Prusa Connect" are trademarks of Prusa Research a.s., used here only to say
> which printers and software this works with.

A driver module for Original Prusa printers with an Einsy RAMBo board: the
MK2.5, MK2.5S, MK3 and MK3S. The server runs it on the Raspberry Pi beside the
printers, and dials each printer an endpoint names through it. No PrusaLink
runs in between.

The driver speaks PrusaLink's serial protocol byte for byte.
[ADR-20261120-6nt](docs/decisions/20261120-6nt-einsy-printers-are-driven-over-their-serial-line-by-the.md)
says what it keeps and where it differs.
[ADR-20261123-sat](core/docs/decisions/20261123-sat-a-printer-driver-may-run-in-a-module-process-and-the-host.md)
says how the server reaches a driver in a module.

## Adding a printer

Install the module, then add one endpoint for each printer. The endpoint's
connector is the module's instance name, and its address is the printer's
serial device:

| printer on | address |
|---|---|
| USB | `/dev/serial/by-id/usb-Prusa_Research__prusa3d.com__Original_Prusa_i3_MK3_CZPX...-if00` |
| the Raspberry Pi header | `/dev/ttyAMA0` |

The user the server runs as needs the `dialout` group for the serial devices
and the `gpio` group for the reset line on the Pi header.

## Settings

| key | default | what it sets |
|---|---|---|
| `spool` | the module's data directory | the folder uploaded files are kept in, one folder for each printer below it |
| `trace` | none | a folder to write every serial line to, one file for each printer |
| `reset_chip` | `/dev/gpiochip0` | the GPIO character device whose line 22 resets a printer on the Pi header |

## A print in the module

A file prints from the spool line by line. If the module's process stops,
the print stops with it. The server holds an upgrade, a switch-off and a
settings change while one of the module's printers prints. A crash or a
power cut is not held, and a power panic is picked up again when the printer
asks for it.

## Building

The core is the git submodule in `core/`, pinned to the commit whose sdk this
module builds against. Clone with `git clone --recurse-submodules`, or run
`git submodule update --init` in a clone.

```sh
make check     # lint, build, vet and test
make release   # this platform's release in bin/release
GOOS=linux GOARCH=arm make release   # the Raspberry Pi release
```

`module.yaml` is `module.head.yaml` with the driver block the code describes
appended. Edit the head, then run `make describe` to write the whole file
again.

## License

Copyright (C) 2026 Filip Růžička

This program is free software: you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free Software
Foundation, either version 3 of the License, or (at your option) any later
version. [`LICENSE`](LICENSE) holds the full text. Anyone who redistributes
it, changed or not, must keep these copyright and licence notices and credit
the authors.

The driver ports the serial protocol, patterns and state rules of
[PrusaLink](https://github.com/prusa3d/Prusa-Link), Copyright (C) Prusa
Research a.s., which is under the GPL. Each Go file names the PrusaLink file
it comes from.

The core submodule in `core/`, including the sdk this module builds against,
belongs to Prusa Research a.s. and is under its own licence, OCL v1.1 + Micro
v1 + NoSaaS v1 + SWAtt v1 (see `core/LICENSE`). This repository's licence does
not cover it.
