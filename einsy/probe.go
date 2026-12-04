package einsy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

const (
	// printerBootWait is how long a printer takes to boot after a reset.
	printerBootWait = 8 * time.Second

	// probeTimeout bounds the wait for the printer's answer to the probe.
	probeTimeout = 5 * time.Second
)

// printerTypes are the answers to M862.2 Q, PrusaLink's PRINTER_TYPES. The
// five-digit codes come while the MMU is enabled: 2xxxx from the MK2.5 and
// MK2.5S, and from the MK3 and MK3S before firmware 3.13; 3xxxx from the MK3
// and MK3S since 3.13.
var printerTypes = map[int]string{
	250: "MK2.5", 20250: "MK2.5",
	252: "MK2.5S", 20252: "MK2.5S",
	300: "MK3", 20300: "MK3", 30300: "MK3",
	302: "MK3S", 20302: "MK3S", 30302: "MK3S",
}

var (
	errNotSupported = errors.New("einsy: the printer is not supported")
	errBusy         = errors.New("einsy: the printer is busy")
	errAttention    = errors.New("einsy: the printer wants user attention")
	errNoAnswer     = errors.New("einsy: a printer did not answer in time")
)

// probed is what a printer said about itself when the port opened.
type probed struct {
	model    string
	code     int
	firmware string
}

// probe asks the printer what it is, PrusaLink's SerialAdapter._get_info: it
// writes `PRUSA Fir` and `M862.2 Q` unnumbered, with no ok awaited, and reads
// lines for five seconds. A printer that answers both is usable.
func probe(ctx context.Context, w io.Writer, lines <-chan string) (probed, error) {
	if _, err := io.WriteString(w, "PRUSA Fir\nM862.2 Q\n"); err != nil {
		return probed{}, fmt.Errorf("einsy: probe: %w", err)
	}

	deadline := time.NewTimer(probeTimeout)
	defer deadline.Stop()

	var got probed

	for {
		select {
		case <-ctx.Done():
			return probed{}, fmt.Errorf("einsy: probe: %w", ctx.Err())
		case <-deadline.C:
			return probed{}, errNoAnswer
		case line, ok := <-lines:
			if !ok {
				return probed{}, errNoAnswer
			}

			if err := got.read(line); err != nil {
				return probed{}, err
			}

			if got.model != "" && got.firmware != "" {
				return got, nil
			}
		}
	}
}

func (p *probed) read(line string) error {
	if m, ok := matchLine(rePrinterType, line); ok {
		code, _ := strconv.Atoi(m.group("code")) // the pattern holds digits only
		model, known := printerTypes[code]

		if !known {
			return fmt.Errorf("%w: type %d", errNotSupported, code)
		}

		p.model, p.code = model, code

		return nil
	}

	if m, ok := matchLine(reFirmware, line); ok {
		p.firmware = m.group("version")

		return nil
	}

	if _, ok := matchLine(reBusy, line); ok {
		return errBusy
	}

	if _, ok := matchLine(reAttention, line); ok {
		return errAttention
	}

	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("einsy: %w", ctx.Err())
	}
}
