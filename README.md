<p align="center">
  <img src="docs/icon.png" alt="" width="256">
</p>

<h1 align="center">Einsy RAMBo Connector (MK3S) for Prusa Connect (local)</h1>

> **Unofficial personal project.** This driver is written and maintained by
> Filip Růžička in a private capacity. It is not made, endorsed, supported or
> reviewed by Prusa Research a.s. Please don't contact Prusa Research support
> about it; open an issue here instead. "Prusa", "Original Prusa", "PrusaLink"
> and "Prusa Connect" are trademarks of Prusa Research a.s., used here only to
> say which printers and software this works with.

`einsy` is a driver for Original Prusa printers with an Einsy RAMBo board: the
MK2.5, MK2.5S, MK3 and MK3S. It runs as an extension in Prusa Connect (local),
typically on a Raspberry Pi next to the printers, and talks to each printer
directly over its serial line. No PrusaLink is needed in between.

The driver speaks PrusaLink's serial protocol byte for byte.
[ADR-20261120-6nt](docs/decisions/20261120-6nt-einsy-printers-are-driven-over-their-serial-line-by-the.md)
describes what it keeps and where it differs, and
[ADR-20261123-sat](.core/docs/decisions/20261123-sat-a-printer-driver-may-run-in-a-module-process-and-the-host.md)
describes how the server talks to a driver running as an extension.

## Adding a printer

Install the extension, then add one endpoint for each printer. Set the
endpoint's connector to the extension's instance name, and its address to the
printer's serial device:

| Printer connected over | Address |
|---|---|
| USB | `/dev/serial/by-id/usb-Prusa_Research__prusa3d.com__Original_Prusa_i3_MK3_CZPX...-if00` |
| Raspberry Pi GPIO header | `/dev/ttyAMA0` |

The user the server runs as must be in the `dialout` group to open serial
devices, and in the `gpio` group to reset a printer on the Pi header.

## Settings

| Key | Default | Description |
|---|---|---|
| `spool` | the extension's data directory | Where uploaded files are kept, in one subfolder per printer. |
| `trace` | none | A folder to log every serial line to, one file per printer. |
| `reset_chip` | `/dev/gpiochip0` | The GPIO chip whose line 22 resets a printer on the Pi header. |

## How printing works

Files print from the spool line by line, streamed by the extension. If the
extension's process stops, the print stops with it. To prevent that, the
server postpones upgrading the extension, switching it off and changing its
settings while any of its printers is printing. A crash or power cut can't be postponed. After a power
panic, the print resumes when the printer asks for it.

## Building

The Prusa Connect core is a git submodule in `.core/`, pinned to the release
whose SDK this extension builds against. Clone with
`git clone --recurse-submodules`, or run `git submodule update --init` in an
existing clone.

```sh
make check                           # lint, build, vet and test
make release                         # release for this platform in bin/release
GOOS=linux GOARCH=arm make release   # release for the Raspberry Pi
```

`module.yaml` is generated: it is `module.head.yaml` plus the driver block
described by the code. Edit `module.head.yaml`, then run `make describe` to
regenerate it.

## License

Copyright (C) 2026 Filip Růžička

This program is free software: you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free Software
Foundation, either version 3 of the License, or (at your option) any later
version. See [`LICENSE`](LICENSE) for the full text. Anyone who redistributes
it, modified or not, must keep these copyright and license notices and credit
the authors.

The driver is a port of the serial protocol, patterns and state handling of
[PrusaLink](https://github.com/prusa3d/Prusa-Link), Copyright (C) Prusa
Research a.s., licensed under the GPL. Each Go file names the PrusaLink file
it is based on.

The `.core/` submodule, including the SDK this extension builds against, belongs
to Prusa Research a.s. and has its own license, OCL v1.1 + Micro v1 + NoSaaS
v1 + SWAtt v1 (see `.core/LICENSE`). This repository's license does not cover
it.
