package einsy

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// Power panic, PrusaLink's PPData, FilePrinter.write_file_stats, PPRecovery and
// power_panic_observed. The printer saves the number of the last line it ran
// to its EEPROM when the power drops; the host keeps which file it printed and
// how its line numbers map to the file's gcodes.
const (
	// ppHold keeps the port closed after INT4, while the printer parks.
	ppHold = 10 * time.Second

	// ppMovesDelay lets a printer on USB finish its recovery moves before
	// opening the port resets it, PrusaLink's PP_MOVES_DELAY.
	ppMovesDelay = 20 * time.Second

	// eepromFilePosition reads the line the printer last ran:
	// EEPROM_FILE_POSITION, four bytes at 0x0F91.
	eepromFilePosition = "D3 Ax0F91 C4"
)

var errNoRecovery = errors.New("einsy: no print to recover")

// ppData is PrusaLink's power panic file, with its field names.
type ppData struct {
	FilePath      string `json:"file_path"`    // the storage-prefixed path on the spool
	ConnectPath   string `json:"connect_path"` // the same, as the job reported it
	MessageNumber int    `json:"message_number"`
	GCodeNumber   int    `json:"gcode_number"`
	UsingRPiPort  bool   `json:"using_rip_port"`
}

// ppFile is where one endpoint's power panic file lives. It is named by the
// port and not by the printer, because the driver reads it before it opens
// the port.
func ppFile(spool, address string) string {
	return filepath.Join(spool, "power-panic-"+filepath.Base(address)+".json")
}

// waitAfterPowerPanic is power_panic_delay: a printer on USB that lost power
// mid-print is given time to move before the port's DTR resets it.
func waitAfterPowerPanic(ctx context.Context, file string, log *slog.Logger) error {
	data, err := readPowerPanic(file)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.WarnContext(ctx, "einsy: ignoring the power panic file", "err", err)
		}

		return nil
	}

	if data.UsingRPiPort {
		return nil
	}

	return sleep(ctx, ppMovesDelay)
}

// readPowerPanic is PrusaLink's load_pp_data. A file that is there but does
// not read as one, such as one a power cut left empty, is deleted, so it is in
// the way of neither the next start nor the next print.
func readPowerPanic(file string) (ppData, error) {
	var data ppData

	raw, err := os.ReadFile(file)
	if err != nil {
		return data, err
	}

	err = json.Unmarshal(raw, &data)
	if err == nil && data.FilePath == "" {
		err = errors.New("it names no file") // null, {} and the like
	}

	if err != nil {
		err = fmt.Errorf("%s is invalid: %w", file, err)
		if rmErr := os.Remove(file); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
	}

	return data, err
}

// onNumberChanged is FilePrinter.serial_message_number_changed: an M110 went
// out during a print, so the line numbers start again, and the file says
// which gcode the next line is. It runs on the queue's goroutine.
//
// ponytail: PrusaLink subtracts the gcodes still unsent; the queue sends the
// M110 of a print before any of its gcodes, so none are.
func (s *Session) onNumberChanged(number int) {
	job := s.currentJob()
	if job == nil {
		return
	}

	s.writePowerPanic(ppData{
		FilePath:      job.path,
		ConnectPath:   "/" + job.path,
		MessageNumber: number,
		GCodeNumber:   job.gcodeNumber() + 1,
		UsingRPiPort:  s.opts.rpi,
	})
}

func (s *Session) writePowerPanic(data ppData) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}

	// A new file replaces the old one, so a power cut during the write leaves
	// the old file whole instead of an empty or half-written one.
	file := ppFile(s.opts.spool, s.opts.path)
	tmp := file + ".tmp"

	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		s.log.Warn("einsy: no power panic file", "err", err)

		return
	}

	_, err = f.Write(raw)
	err = errors.Join(err, f.Sync(), f.Close())

	if err == nil {
		err = os.Rename(tmp, file)
	}

	if err != nil {
		_ = os.Remove(tmp) // a failed write leaves nothing behind
		s.log.Warn("einsy: no power panic file", "err", err)
	}
}

func (s *Session) removePowerPanic() {
	_ = os.Remove(ppFile(s.opts.spool, s.opts.path)) // absent is fine
}

// onPowerPanic is INT4: the printer is losing power. The stream stops where
// it is, the print shows as paused, and the port closes for ppHold, as
// PrusaLink holds it; the host dials again after that.
func (s *Session) onPowerPanic(match) {
	if job := s.currentJob(); job != nil {
		job.powerPanic()
	}

	s.mu.Lock()
	s.inPowerPanic = true
	s.mu.Unlock()

	s.update(func(m *machine, _ time.Time) { m.paused() })

	go func() {
		select {
		case <-time.After(ppHold):
		case <-s.done:
		}

		s.end()
	}()
}

// onRecoveryReady is the printer asking the host to pick its print up again.
// The printer repeats it on every M79 while it waits, so a recovery already
// under way ignores it, as PrusaLink's does.
func (s *Session) onRecoveryReady(match) {
	if s.currentJob() != nil {
		return
	}

	go func() {
		ctx, cancel := context.WithCancel(
			context.Background(),
		) //nolint:contextcheck // runs past the line that started it
		defer cancel()

		go func() {
			select {
			case <-s.done:
				cancel()
			case <-ctx.Done():
			}
		}()

		if err := s.recover(ctx); err != nil {
			s.log.WarnContext(ctx, "einsy: power panic recovery failed", "err", err)
			_ = s.run(ctx, "M117 \x7eRecovery failed", "M603")
		}
	}()
}

// recover is PPRecovery.
func (s *Session) recover(ctx context.Context) error {
	data, err := readPowerPanic(ppFile(s.opts.spool, s.opts.path))
	if err != nil {
		return fmt.Errorf("%w: %w", errNoRecovery, err)
	}

	line, err := s.lastLine(ctx)
	if err != nil {
		return err
	}

	if err = s.q.do(ctx, func() { s.q.number = line }); err != nil {
		return err
	}

	f, size, err := s.files.open(data.FilePath)
	if err != nil {
		return fmt.Errorf("einsy: the file the printer printed has gone: %w", err)
	}

	stats, err := scanStats(f)
	if err != nil {
		_ = f.Close() // the scan error is the one worth reporting

		return err
	}

	job := newHostPrint(data.FilePath, s.now())
	job.from = data.GCodeNumber + (line - data.MessageNumber) - 1
	job.recovering = true

	s.mu.Lock()
	s.job = job
	s.mu.Unlock()

	s.update(func(m *machine, _ time.Time) { m.startPrinting(); m.paused() })
	s.report(connectorapi.JobOutcomePath, nil)
	s.report(connectorapi.JobIDPath, job.id)
	s.report(connectorapi.JobPathPath, "/"+job.path)
	s.report(connectorapi.JobDisplayPath, path.Base(job.path))

	streamCtx := context.WithoutCancel(ctx)

	s.wg.Go(func() {
		defer func() { _ = f.Close() }() // read-only

		s.stream(streamCtx, job, f, size, stats)
	})

	return nil
}

// lastLine reads the number of the line the printer last ran from its
// EEPROM, four bytes little-endian.
func (s *Session) lastLine(ctx context.Context) (int, error) {
	for _, m := range s.askAll(ctx, eepromFilePosition, reD3Output) {
		b, err := hex.DecodeString(strings.ReplaceAll(m.group("data"), " ", ""))
		if err == nil && len(b) >= 4 {
			return int(binary.LittleEndian.Uint32(b)), nil
		}
	}

	return 0, fmt.Errorf("%w: the printer did not say where it stopped", errNoRecovery)
}
