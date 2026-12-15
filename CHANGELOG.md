# Changelog

## 0.1.1 - 2026-12-15

### Fixed

- A print from the SD card whose path holds a control character is refused.
  A newline in it crashed the driver, and a CR split the M23 line on the
  printer, so the rest ran as a line of its own past the refused gcode words.

## 0.1.0 - 2026-12-04

### Added

- A driver module for the Original Prusa MK2.5, MK2.5S, MK3 and MK3S. The
  server drives each printer over USB or the Raspberry Pi header through it,
  without PrusaLink. It prints from the server and from the printer's SD card,
  and it picks a print up again after a power panic.

It includes these PrusaLink fixes from December 2026:

- An MK3 with the MMU enabled on firmware 3.13 or newer (type 30300) is no
  longer refused as unsupported.
- A power cut while the power panic file is written no longer leaves it empty
  or half written.
- A power panic file that does not read is deleted, at start-up and when a
  recovery fails on it.
- Speed, flow and temperatures are refused while the printer is busy, waits
  for the user or has failed, and a nozzle target below 170 °C is refused
  during a print.
