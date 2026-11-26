// Package einsy drives a printer with an Einsy RAMBo board (the MK2.5, MK2.5S,
// MK3 and MK3S) over its serial line, without PrusaLink in between.
//
// The wire is the one PrusaLink speaks, ported from its prusa/link/serial
// package without changing a byte: 115200 baud 8N1, one instruction in flight,
// numbered lines `N<n> <gcode> *<xor>` for printing, `Resend: <n>` answered
// from a history of 100 lines, and a stall that re-sends the instruction the
// printer lost. A line from the printer goes to the first pattern that matches
// it, in the order PrusaLink tries them: `ok` first, then what the instruction
// in flight captures, then everything else.
//
// The code is laid out for Go: the queue's state belongs to one goroutine, and
// lines, enqueues and timer ticks reach it over channels where PrusaLink used
// threads, locks and blinker signals.
package einsy
