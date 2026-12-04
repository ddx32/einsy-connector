package einsy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// defaultResetChip is the GPIO character device of the RPi header on every
// Pi before the Pi 5.
const defaultResetChip = "/dev/gpiochip0"

// ErrInvalidConfig reports a config block this driver cannot act on.
var ErrInvalidConfig = errors.New("einsy: invalid configuration")

// Dialect is what the host needs to know of this driver before it runs: an
// endpoint names a serial device, and the state set. The module's manifest
// carries it, and a test holds the two together.
func Dialect() connectorapi.Dialect {
	return connectorapi.Dialect{Needs: connectorapi.NeedsAddress, States: states()}
}

// Config is the module's settings, as the operator wrote them over the
// defaults module.yaml declares.
type Config struct {
	Spool     string `json:"spool,omitempty"`
	Trace     string `json:"trace,omitempty"`
	ResetChip string `json:"reset_chip,omitempty"`
}

// Driver is the connectorapi.Outbound the module runs. It holds no
// printer; each printer is a Session.
type Driver struct {
	cfg Config
	log *slog.Logger
}

var _ connectorapi.Outbound = (*Driver)(nil)

// New builds a Driver from its spec.
func New(spec connectorapi.Spec) (connectorapi.Driver, error) {
	cfg := Config{Spool: "./storage/einsy", ResetChip: defaultResetChip}
	if err := spec.DecodeConfig(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}

	log := spec.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &Driver{cfg: cfg, log: log}, nil
}

// Baseline is everything this driver can do with an Einsy printer.
func (d *Driver) Baseline() connectorapi.Set { return baseline() }

// Connect opens the serial device endpoint.Address names, waits out the
// reset that opening a USB port causes, asks the printer what it is and
// starts the session.
func (d *Driver) Connect(
	ctx context.Context, endpoint connectorapi.Endpoint, profile connectorapi.Set,
) (connectorapi.Session, error) {
	if err := waitAfterPowerPanic(ctx, ppFile(d.cfg.Spool, endpoint.Address), d.log); err != nil {
		return nil, err
	}

	p, err := openPort(endpoint.Address)
	if err != nil {
		return nil, err
	}

	rpi := isRPiPort(endpoint.Address)
	if !rpi {
		// Opening a USB port drops DTR, which resets the printer.
		if err = sleep(ctx, printerBootWait); err != nil {
			_ = p.Close() // the context error is the one worth reporting

			return nil, err
		}
	}

	link := linkOptions{
		path:  endpoint.Address,
		rpi:   rpi,
		reset: d.resetter(p, rpi),
		spool: d.cfg.Spool,
		trace: d.cfg.Trace,
	}

	s, err := connect(ctx, p, d.Baseline().Intersect(profile), link, d.log.With("endpoint", endpoint.Address))
	if err != nil {
		_ = p.Close() // the connect error is the one worth reporting

		return nil, err
	}

	return s, nil
}

// resetter restarts the printer the way its port allows: the GPIO pin on the
// Pi header, DTR over USB.
func (d *Driver) resetter(p *port, rpi bool) func(context.Context) error {
	if rpi {
		chip := d.cfg.ResetChip

		return func(ctx context.Context) error { return resetPi(ctx, chip) }
	}

	return p.blipDTR
}

// linkOptions is what Connect learned about the port.
type linkOptions struct {
	path  string
	rpi   bool
	reset func(context.Context) error
	spool string // the folder below which each printer gets one of its own
	trace string // the folder for serial traces, empty for none
}

func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, folderMode); err != nil {
		return fmt.Errorf("einsy: spool %s: %w", dir, err)
	}

	return nil
}
