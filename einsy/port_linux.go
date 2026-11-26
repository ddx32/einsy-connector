package einsy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
)

// port is the printer's serial line, opened as PrusaLink's Serial class opens
// it: raw 8N1 at 115200, no flow control, and HUPCL off so closing the port
// does not reset the printer. The file is non-blocking, so Go's poller serves
// reads and Close interrupts one.
type port struct {
	*os.File
}

func openPort(path string) (*port, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("einsy: open %s: %w", path, err)
	}

	if cfgErr := configure(fd); cfgErr != nil {
		_ = unix.Close(fd) // the configure error is the one worth reporting

		return nil, fmt.Errorf("einsy: configure %s: %w", path, cfgErr)
	}

	return &port{os.NewFile(uintptr(fd), path)}, nil
}

func configure(fd int) error {
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return fmt.Errorf("read the line settings: %w", err)
	}

	t.Cflag &^= unix.PARENB | unix.CSTOPB | unix.CRTSCTS | unix.HUPCL | unix.CSIZE | unix.CBAUD
	t.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL | unix.B115200
	t.Lflag &^= unix.ICANON | unix.ECHO | unix.ECHOE | unix.ECHONL | unix.ECHOK | unix.ISIG | unix.IEXTEN
	t.Iflag &^= unix.IXON | unix.IXOFF | unix.IXANY | unix.IGNBRK | unix.ISTRIP |
		unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IUCLC | unix.PARMRK
	t.Oflag &^= unix.OPOST | unix.ONLCR | unix.OCRNL
	// PrusaLink sets VMIN 0 and reads only after select() says there is
	// data. Go's poller reads first and waits on EAGAIN, and with VMIN 0 an
	// empty line reads as 0 bytes, which is end of file. VMIN 1 makes it
	// EAGAIN.
	t.Cc[unix.VTIME] = 0
	t.Cc[unix.VMIN] = 1
	t.Ispeed = unix.B115200
	t.Ospeed = unix.B115200

	if err = unix.IoctlSetTermios(fd, unix.TCSETSF, t); err != nil {
		return fmt.Errorf("write the line settings: %w", err)
	}

	if err = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH); err != nil {
		return fmt.Errorf("flush the input: %w", err)
	}

	// DTR and RTS up. A device that is no terminal (a pty in a test) has
	// neither, which PrusaLink tolerates too.
	err = unix.IoctlSetPointerInt(fd, unix.TIOCMBIS, unix.TIOCM_DTR|unix.TIOCM_RTS)
	if err != nil && !errors.Is(err, unix.ENOTTY) && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("raise DTR and RTS: %w", err)
	}

	return nil
}

// setDTR drives the DTR line. Over USB, the Einsy's 32u2 resets the printer
// when DTR drops.
func (p *port) setDTR(up bool) error {
	raw, err := p.SyscallConn()
	if err != nil {
		return fmt.Errorf("einsy: DTR: %w", err)
	}

	req := uint(unix.TIOCMBIC)
	if up {
		req = unix.TIOCMBIS
	}

	var ioErr error

	err = raw.Control(func(fd uintptr) {
		ioErr = unix.IoctlSetPointerInt(int(fd), req, unix.TIOCM_DTR)
	})
	if err != nil {
		return fmt.Errorf("einsy: DTR: %w", err)
	}

	if ioErr != nil {
		return fmt.Errorf("einsy: DTR: %w", ioErr)
	}

	return nil
}

// blipDTR resets a printer on USB and waits for it to boot, PrusaLink's
// _blip_dtr.
func (p *port) blipDTR(ctx context.Context) error {
	if err := p.setDTR(false); err != nil {
		return err
	}

	if err := p.setDTR(true); err != nil {
		return err
	}

	return sleep(ctx, printerBootWait)
}

// rpiUART is PrusaLink's pattern widened by the serdev levels a newer
// kernel puts between the UART and its tty (seen on a Pi Zero 2 W with
// Raspberry Pi OS 13: .../3f201000.serial/3f201000.serial:0/3f201000.serial:0.0/tty/ttyAMA0).
// PrusaLink's own pattern misses that path and treats the header as USB.
var rpiUART = regexp.MustCompile(`^/sys/devices/platform/soc/[^./]*\.serial/(.*/)?tty/ttyAMA\d+$`)

// isRPiPort tells whether path is the Raspberry Pi's own UART, wired to the
// Einsy's RPi header, PrusaLink's is_rpi_port. Such a port does not reset the
// printer when it opens, and resets it through a GPIO pin instead of DTR.
func isRPiPort(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}

	name := filepath.Base(resolved)
	if !strings.HasPrefix(name, "ttyAMA") {
		return false
	}

	dev, err := filepath.EvalSymlinks("/sys/class/tty/" + name)
	if err != nil {
		return false
	}

	return rpiUART.MatchString(dev)
}
