package einsy

import (
	"context"
	"regexp"
	"strconv"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

type regexpT = regexp.Regexp

// Where a reading lands in the state tree: the paths the xBuddy dialect
// writes, so a client reads an MK3 and an MK4 at the same addresses.
const (
	statePath       = "/state"
	bedPath         = "/temperature/bed"
	bedTargetPath   = "/temperature/bed_target"
	speedPath       = "/speed"
	flowPath        = "/flow"
	axisXPath       = "/axis/x"
	axisYPath       = "/axis/y"
	axisZPath       = "/axis/z"
	buildVolumeRoot = "/build_volume/"
	head            = connectorapi.ToolID("0")
)

// The cadence of PrusaLink's pollers.
const (
	pollInterval      = 1 * time.Second
	keepaliveInterval = 12 * time.Second // PrusaLink's KEEPALIVE_INTERVAL
	reportCheck       = 10 * time.Second
	reportTimeout     = 60 * time.Second // PrusaLink's REPORTING_TIMEOUT
	secondsPerMinute  = 60
)

// buildVolumes are the printable volumes in millimetres, x, y and z.
//
//nolint:gochecknoglobals // a lookup table, read-only.
var buildVolumes = map[string][3]int{
	"MK2.5": {250, 210, 200}, "MK2.5S": {250, 210, 200},
	"MK3": {250, 210, 210}, "MK3S": {250, 210, 210},
}

// install hooks the session's readings onto the parser. They run on the
// queue's goroutine, so they may touch the queue's own state and must never
// wait on the queue.
func (s *Session) install() {
	s.p.add(reTemperature, 0, s.onTemperature)
	s.p.add(rePosition, 0, s.onPosition)
	s.p.add(reFan, 0, s.onFan)
	s.p.add(rePrintInfo, 0, s.onPrintInfo)
	s.p.add(reHeating, 0, s.onHeating)
	s.p.add(reHeatingHotend, 0, s.onHeatingHotend)
	s.p.add(reBusy, 0, func(match) { s.update(func(m *machine, _ time.Time) { m.busy() }) })
	s.p.add(reAttention, 0, s.onAttention)
	s.p.add(reAttentionReason, 0, s.onAttention)
	s.p.add(reError, 0, func(match) { s.update(func(m *machine, _ time.Time) { m.error() }) })
	s.p.add(rePaused, 0, s.onPaused)
	s.p.add(reResumed, 0, s.onResumed)
	s.p.add(reCancel, 0, s.onCancel)
	s.p.add(rePausePrint, 0, func(match) { s.fromPrinter(s.pause) })
	s.p.add(reResumePrint, 0, func(match) { s.fromPrinter(s.resume) })
	s.p.add(rePrinterBoot, 0, s.onBoot)
	s.p.add(reFileOpen, 0, s.onFileOpen)
	s.p.add(reStartPrint, 0, s.onSDStart)
	s.p.add(rePrintDone, 0, s.onSDDone)
	s.p.add(reSDPresent, 0, s.onSDPresent)
	s.p.add(reSDEjected, 0, s.onSDEjected)
	s.p.add(rePowerPanic, 0, s.onPowerPanic)
	s.p.add(rePPRecover, 0, s.onRecoveryReady)
	s.p.add(rePPAutoRec, 0, s.onRecoveryReady)
}

func (s *Session) onTemperature(m match) {
	s.mu.Lock()
	s.lastReport = s.now()
	s.mu.Unlock()

	s.report(connectorapi.ToolPath(head, connectorapi.NozzleTemp), formatFloat(m.group("ntemp")))
	s.report(connectorapi.ToolPath(head, connectorapi.NozzleTargetTemp), formatFloat(m.group("set_ntemp")))
	s.report(bedPath, formatFloat(m.group("btemp")))
	s.report(bedTargetPath, formatFloat(m.group("set_btemp")))
}

func (s *Session) onHeating(m match) {
	s.report(connectorapi.ToolPath(head, connectorapi.NozzleTemp), formatFloat(m.group("ntemp")))
	s.report(bedPath, formatFloat(m.group("btemp")))
}

func (s *Session) onHeatingHotend(m match) {
	s.report(connectorapi.ToolPath(head, connectorapi.NozzleTemp), formatFloat(m.group("ntemp")))
}

func (s *Session) onPosition(m match) {
	s.report(axisXPath, formatFloat(m.group("x")))
	s.report(axisYPath, formatFloat(m.group("y")))
	s.report(axisZPath, formatFloat(m.group("z")))
}

func (s *Session) onFan(m match) {
	s.report(connectorapi.ToolPath(head, connectorapi.PrintFanRPM), formatFloat(m.group("print_rpm")))
	s.report(connectorapi.ToolPath(head, connectorapi.HeatbreakFanRPM), formatFloat(m.group("hotend_rpm")))
}

// onPrintInfo reads M73's answer. The firmware reports a NORMAL and a
// SILENT line; the NORMAL one is read.
//
// ponytail: PrusaLink picks the line of the print mode it reads from the
// EEPROM; a printer in silent mode shows normal-mode estimates here.
func (s *Session) onPrintInfo(m match) {
	if m.group("mode") != "NORMAL" {
		return
	}

	progress, err := strconv.Atoi(m.group("progress"))
	if err != nil || progress < 0 {
		return
	}

	switch s.state() {
	case statePrinting, statePaused:
	default:
		return
	}

	s.report(connectorapi.JobProgressPath, progress)

	if remaining, convErr := strconv.Atoi(m.group("remaining")); convErr == nil && remaining >= 0 {
		s.report(connectorapi.JobTimeRemainingPath, remaining*secondsPerMinute)
	}
}

func (s *Session) onAttention(match) {
	s.update(func(m *machine, now time.Time) { m.attention(now) })
}

func (s *Session) onPaused(match) {
	if job := s.currentJob(); job != nil {
		job.pause()
	}

	s.update(func(m *machine, _ time.Time) { m.paused() })
}

func (s *Session) onResumed(match) {
	if job := s.currentJob(); job != nil {
		job.resume()
	}

	s.update(func(m *machine, _ time.Time) { m.resumed() })
}

// onCancel is the printer's own stop, from its menu or after M603.
func (s *Session) onCancel(match) {
	if job := s.currentJob(); job != nil {
		job.stop()
	}

	s.endSDPrint(connectorapi.JobCancelled)
	s.update(func(m *machine, now time.Time) { m.stopped(now) })
}

// onBoot is the printer starting again: whatever was in flight is lost. It
// runs on the queue's goroutine, so it clears the queue directly.
func (s *Session) onBoot(match) {
	job := s.currentJob()
	if job != nil {
		job.stop()
	}

	s.mu.Lock()
	wasPowerPanic := s.inPowerPanic
	s.inPowerPanic = false
	s.mu.Unlock()

	s.endSDPrint(connectorapi.JobCancelled)
	s.q.printerReconnected(job != nil, wasPowerPanic)
	s.update(func(m *machine, now time.Time) { m.restarted(now) })

	s.q.priority = append(s.q.priority, mustInstruction("M155 S2 C7"))
}

// fromPrinter runs a command the printer's menu asked the host for, off the
// queue's goroutine because it waits on the queue.
func (s *Session) fromPrinter(cmd func(context.Context) (connectorapi.Result, error)) {
	go func() {
		if _, err := cmd(context.Background()); err != nil {
			s.log.Warn("einsy: a command from the printer's menu failed", "err", err)
		}
	}()
}

// reportStatic writes what does not change while the session lasts.
func (s *Session) reportStatic(model, nozzle string) {
	s.report(connectorapi.ToolCountPath, 1)
	s.report(connectorapi.ToolPath(head, connectorapi.ToolEnabled), true)
	s.report(connectorapi.ToolPath(head, connectorapi.ToolType), connectorapi.ToolTypeHead)
	s.report(connectorapi.ToolPath(head, connectorapi.ToolActive), true)

	if nozzle != "" {
		s.report(connectorapi.ToolPath(head, connectorapi.FeatureNozzleDiameter), formatFloat(nozzle))
	}

	if v, ok := buildVolumes[model]; ok {
		s.report(buildVolumeRoot+"x", v[0])
		s.report(buildVolumeRoot+"y", v[1])
		s.report(buildVolumeRoot+"z", v[2])
	}

	s.update(func(*machine, time.Time) {})
	s.report(statePath, string(s.state()))
}

// poll is PrusaLink's printer_polling, cut to what this dialect reports:
// speed and flow every second, the keepalive, and M155 again when the
// printer stopped reporting.
func (s *Session) poll(ctx context.Context) {
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()

	var lastKeepalive, lastCheck time.Time

	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}

		now := s.now()
		s.update(func(m *machine, now time.Time) { m.tick(now) })

		s.refreshSD(ctx)
		s.pollSD(ctx)
		s.pollPercent(ctx, "M220", speedPath)
		s.pollPercent(ctx, "M221", flowPath)

		if job := s.currentJob(); job != nil {
			s.report(connectorapi.JobTimePrintingPath, int(job.printing(now).Seconds()))
		}

		if now.Sub(lastKeepalive) >= keepaliveInterval {
			lastKeepalive = now
			_ = s.run(ctx, `M79 S"PL"`) // a missed keepalive is sent again in twelve seconds
		}

		if now.Sub(lastCheck) >= reportCheck {
			lastCheck = now
			s.renewReports(ctx, now)
		}
	}
}

func (s *Session) pollPercent(ctx context.Context, line, path string) {
	m, ok := s.ask(ctx, line, rePercent)
	if !ok {
		return
	}

	if v, err := strconv.Atoi(m.group("percent")); err == nil {
		s.report(path, v)
	}
}

func (s *Session) renewReports(ctx context.Context, now time.Time) {
	s.mu.Lock()
	silent := now.Sub(s.lastReport) > reportTimeout
	s.mu.Unlock()

	if silent {
		_ = s.run(ctx, "M155 S2 C7") // tried again at the next check
	}
}
