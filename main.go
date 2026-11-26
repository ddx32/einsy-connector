// Command einsy is the einsy driver module: it drives MK3-class printers over
// their serial lines, and the server dials them through it.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/prusa-research/prusa-connect-local-einsy/einsy"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/driverwire"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"
)

const (
	name    = "einsy"
	version = "0.1.0"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "-describe" {
		if err := describeTo(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}

	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

// run serves the host until it goes or the process is told to stop.
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return driverwire.Run(
		ctx,
		driverwire.Options{Name: name, Version: version, Build: build},
	) //nolint:wrapcheck // names itself
}

// build makes the driver from the module's settings. A spool the operator
// left empty goes in the module's data directory.
func build(settings json.RawMessage, grants wirerpc.Grants, log *slog.Logger) (connectorapi.Driver, error) {
	var held einsy.Config
	if len(settings) > 0 {
		if err := json.Unmarshal(settings, &held); err != nil {
			return nil, fmt.Errorf("%w: %w", einsy.ErrInvalidConfig, err)
		}
	}

	if held.Spool == "" && grants.Data != "" {
		held.Spool = filepath.Join(grants.Data, "spool")
	}

	config, err := json.Marshal(held)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", einsy.ErrInvalidConfig, err)
	}

	return einsy.New(connectorapi.Spec{Type: name, Config: config, Logger: log})
}

// describeTo writes the manifest's driver block: what the host needs of this
// driver before the module runs. module.yaml carries it, and a test holds the
// two together.
func describeTo(w io.Writer) error {
	driver, err := einsy.New(connectorapi.Spec{Type: name})
	if err != nil {
		return err
	}

	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")

	return encoder.Encode(block{Dialect: einsy.Dialect(), Baseline: driver.Baseline()})
}

// block is the manifest's driver block, with the field names sdk/manifest
// reads.
type block struct {
	Dialect  connectorapi.Dialect `json:"dialect"`
	Baseline connectorapi.Set     `json:"baseline"`
}
