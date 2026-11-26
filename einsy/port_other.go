//go:build !linux

package einsy

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// A serial line needs Linux's termios. On other systems the path opens as a
// plain file with no line settings, so the probe fails on a real port.
var errNoSerial = errors.New("einsy: serial ports are supported on Linux only")

type port struct {
	*os.File
}

func openPort(path string) (*port, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoSerial, err)
	}

	return &port{f}, nil
}

func (*port) blipDTR(context.Context) error { return errNoSerial }

func isRPiPort(string) bool { return false }

func resetPi(context.Context, string) error { return errNoSerial }
