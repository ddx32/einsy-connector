package einsy

import (
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// The states this dialect reports at /state, PrusaLink's set without READY.
const (
	stateIdle      connectorapi.StateName = "IDLE"
	stateBusy      connectorapi.StateName = "BUSY"
	statePrinting  connectorapi.StateName = "PRINTING"
	statePaused    connectorapi.StateName = "PAUSED"
	stateFinished  connectorapi.StateName = "FINISHED"
	stateStopped   connectorapi.StateName = "STOPPED"
	stateAttention connectorapi.StateName = "ATTENTION"
	stateError     connectorapi.StateName = "ERROR"
)

// The timers of PrusaLink's StateManager.
const (
	// printEndHold keeps FINISHED and STOPPED up this long, so a camera can
	// take the last picture of a print.
	printEndHold = 11 * time.Second

	// attentionHold is how long ATTENTION stays after the printer last said
	// it waits for the user. The firmware repeats the line every two seconds.
	attentionHold = 5 * time.Second
)

// machine is PrusaLink's three-layer state: an override (ATTENTION, ERROR)
// over a print state (PRINTING, PAUSED, FINISHED, STOPPED) over a base state
// (IDLE, BUSY). The session's mutex guards it.
type machine struct {
	base     connectorapi.StateName
	printing connectorapi.StateName
	override connectorapi.StateName

	printEndedAt  time.Time
	attentionSeen time.Time
}

func (m *machine) current() connectorapi.StateName {
	switch {
	case m.override != "":
		return m.override
	case m.printing != "":
		return m.printing
	case m.base != "":
		return m.base
	default:
		return stateIdle
	}
}

func (m *machine) busy() {
	if m.base == "" || m.base == stateIdle {
		m.base = stateBusy
	}
}

func (m *machine) startPrinting() {
	if m.printing == "" || m.printing == statePaused ||
		m.printing == stateFinished || m.printing == stateStopped {
		m.printing = statePrinting
	}
}

func (m *machine) paused() {
	if m.printing == "" || m.printing == statePrinting {
		m.printing = statePaused
	}
}

func (m *machine) resumed() {
	if m.printing == statePaused {
		m.printing = statePrinting
	}
}

func (m *machine) finished(now time.Time) {
	if m.printing == statePrinting {
		m.printing = stateFinished
		m.printEndedAt = now
	}
}

func (m *machine) stopped(now time.Time) {
	if m.printing == statePrinting || m.printing == statePaused {
		m.printing = stateStopped
		m.printEndedAt = now
	}
}

func (m *machine) attention(now time.Time) {
	m.attentionSeen = now
	if m.override != stateError {
		m.override = stateAttention
	}
}

func (m *machine) error() { m.override = stateError }

// confirmed is PrusaLink's instruction_confirmed: an ok clears BUSY, a print
// end that has been shown long enough, and ATTENTION.
func (m *machine) confirmed(now time.Time) {
	if m.base == stateBusy {
		m.base = stateIdle
	}

	if (m.printing == stateFinished || m.printing == stateStopped) &&
		m.override != stateAttention && now.Sub(m.printEndedAt) > printEndHold {
		m.printing = ""
	}

	m.clearAttention()
}

// tick clears an ATTENTION the printer stopped repeating.
func (m *machine) tick(now time.Time) {
	if m.override == stateAttention && now.Sub(m.attentionSeen) > attentionHold {
		m.clearAttention()
	}
}

func (m *machine) clearAttention() {
	if m.override == stateAttention {
		m.override = ""
	}
}

// restarted is the printer booting: it cannot be printing any more, and
// nothing it said before stands.
func (m *machine) restarted(now time.Time) {
	m.stopped(now)
	m.override = ""
	m.busy()
}

// states is the declared state set.
func states() connectorapi.StateSet {
	idle := []connectorapi.Capability{
		VerbSendStateInfo, VerbStartPrint, VerbSetNozzleTemp, VerbSetBedTemp, VerbSendGCode,
		VerbHome, VerbMove, VerbMoveZ, VerbMoveE, VerbDisableSteppers, VerbBeep,
		VerbLoadFilament, VerbUnloadFilament, VerbMeshBedLeveling, VerbResetPrinter,
		connectorapi.VerbFileUpload, VerbSetSpeed, VerbSetFlow,
	}
	printing := []connectorapi.Capability{
		VerbSendStateInfo, VerbPausePrint, VerbStopPrint, VerbSetNozzleTemp, VerbSetBedTemp,
		VerbSetSpeed, VerbSetFlow, connectorapi.VerbFileUpload,
	}
	paused := []connectorapi.Capability{
		VerbSendStateInfo, VerbResumePrint, VerbStopPrint, VerbSetNozzleTemp, VerbSetBedTemp,
		VerbSetSpeed, VerbSetFlow, connectorapi.VerbFileUpload,
	}
	held := []connectorapi.Capability{VerbSendStateInfo, VerbResetPrinter, connectorapi.VerbFileUpload}

	return connectorapi.StateSet{
		States: []connectorapi.DeviceState{
			{Name: stateIdle, DisplayName: "Idle", Accepts: idle},
			{Name: stateBusy, DisplayName: "Busy", Accepts: held},
			{Name: statePrinting, DisplayName: "Printing", Accepts: printing},
			{Name: statePaused, DisplayName: "Paused", Accepts: paused},
			{Name: stateFinished, DisplayName: "Finished", Accepts: idle},
			{Name: stateStopped, DisplayName: "Stopped", Accepts: idle},
			{Name: stateAttention, DisplayName: "Attention", Accepts: held},
			{Name: stateError, DisplayName: "Error", Accepts: held},
		},
		Transitions: transitions(),
	}
}

func transitions() []connectorapi.Transition {
	out := []connectorapi.Transition{
		{From: stateIdle, To: statePrinting, Verb: VerbStartPrint},
		{From: stateFinished, To: statePrinting, Verb: VerbStartPrint},
		{From: stateStopped, To: statePrinting, Verb: VerbStartPrint},
		{From: stateIdle, To: statePrinting},
		{From: statePrinting, To: statePaused, Verb: VerbPausePrint},
		{From: statePrinting, To: statePaused},
		{From: statePaused, To: statePrinting, Verb: VerbResumePrint},
		{From: statePaused, To: statePrinting},
		{From: statePrinting, To: stateStopped, Verb: VerbStopPrint},
		{From: statePaused, To: stateStopped, Verb: VerbStopPrint},
		{From: statePrinting, To: stateStopped},
		{From: statePaused, To: stateStopped},
		{From: statePrinting, To: stateFinished},
		{From: stateFinished, To: stateIdle},
		{From: stateStopped, To: stateIdle},
		{From: stateIdle, To: stateBusy},
		{From: stateBusy, To: stateIdle},
	}

	// ATTENTION and ERROR override whatever was underneath, and give it back.
	for _, s := range []connectorapi.StateName{
		stateIdle, stateBusy, statePrinting, statePaused, stateFinished, stateStopped,
	} {
		out = append(out,
			connectorapi.Transition{From: s, To: stateAttention},
			connectorapi.Transition{From: stateAttention, To: s},
			connectorapi.Transition{From: s, To: stateError},
		)
	}

	return append(out,
		connectorapi.Transition{From: stateError, To: stateBusy},
		connectorapi.Transition{From: stateError, To: stateIdle},
		connectorapi.Transition{From: stateAttention, To: stateError},
	)
}
