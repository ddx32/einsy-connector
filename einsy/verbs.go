package einsy

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// The verbs this dialect carries out, under the names the vocabulary gives
// them, so a client drives an MK3 with the words it drives a Buddy board with.
const (
	VerbSendStateInfo   = connectorapi.Capability("core.command.send_state_info")
	VerbStartPrint      = connectorapi.Capability("core.command.start_print")
	VerbPausePrint      = connectorapi.Capability("core.command.pause_print")
	VerbResumePrint     = connectorapi.Capability("core.command.resume_print")
	VerbStopPrint       = connectorapi.Capability("core.command.stop_print")
	VerbResetPrinter    = connectorapi.Capability("core.command.reset_printer")
	VerbHome            = connectorapi.Capability("core.command.home")
	VerbMeshBedLeveling = connectorapi.Capability("core.command.mesh_bed_leveling")
	VerbDisableSteppers = connectorapi.Capability("core.command.disable_steppers")
	VerbBeep            = connectorapi.Capability("core.command.beep")
	VerbMove            = connectorapi.Capability("core.command.move")
	VerbMoveE           = connectorapi.Capability("core.command.move_e")
	VerbMoveZ           = connectorapi.Capability("core.command.move_z")
	VerbSetSpeed        = connectorapi.Capability("core.command.set_speed")
	VerbSetFlow         = connectorapi.Capability("core.command.set_flow")
	VerbSetNozzleTemp   = connectorapi.Capability("core.command.set_nozzle_temperature")
	VerbSetBedTemp      = connectorapi.Capability("core.command.set_bed_temperature")
	VerbLoadFilament    = connectorapi.Capability("core.command.load_filament")
	VerbUnloadFilament  = connectorapi.Capability("core.command.unload_filament")
	VerbSendGCode       = connectorapi.Capability("core.command.send_gcode")
)

// The bounds of the arguments. The temperatures are the MK3 firmware's own
// ceilings (HEATER_0_MAXTEMP 305 less its 15 degree margin, BED_MAXTEMP 125
// less 5), the rest are xbuddy's.
const (
	maxNozzleTemp = 290
	maxBedTemp    = 120
	// minPrintingNozzleTemp is the lowest nozzle target while printing,
	// PrusaLink's min_temp_nozzle_e; below it the firmware stops extruding.
	minPrintingNozzleTemp = 170
	minPercentFactor      = 20
	maxPercentFactor      = 999
	minFeedrate           = 1
	maxFeedrate           = 65535
	maxRawGCode           = 256
	maxPathLength         = 255
)

// The argument names, as the vocabulary spells them.
const (
	argPath     = "path"
	argAxis     = "axis"
	argX        = "x"
	argY        = "y"
	argFeedrate = "feedrate"
	argLength   = "length"
	argDistance = "distance"
	argSpeed    = "speed"
	argFlow     = "flow"
	argNozzle   = "nozzle_temperature"
	argBed      = "bed_temperature"
	argGCode    = "gcode"
)

func arg(verb connectorapi.Capability, name string) connectorapi.Capability {
	return connectorapi.Capability(string(verb) + "#" + name)
}

func bounded(lo, hi float64, unit connectorapi.Unit) connectorapi.Value {
	return connectorapi.Value{
		Flag: true, Kind: connectorapi.KindInteger, Required: true,
		Min: lo, HasMin: true, Limit: hi, HasLimit: true, Unit: unit,
	}
}

func text(limit float64) connectorapi.Value {
	return connectorapi.Value{Flag: true, Kind: connectorapi.KindString, Required: true, Limit: limit, HasLimit: true}
}

func distance(required bool) connectorapi.Value {
	return connectorapi.Value{
		Flag: true, Kind: connectorapi.KindNumber, Required: required, Unit: connectorapi.UnitMillimeter,
	}
}

func baseline() connectorapi.Set {
	flag := connectorapi.Value{Flag: true}
	feedrate := bounded(minFeedrate, maxFeedrate, connectorapi.UnitMillimeterPerMinute)

	return connectorapi.Set{
		VerbSendStateInfo:            flag,
		VerbStartPrint:               flag,
		arg(VerbStartPrint, argPath): text(maxPathLength),
		VerbPausePrint:               flag,
		VerbResumePrint:              flag,
		VerbStopPrint:                flag,
		VerbResetPrinter:             flag,
		VerbHome:                     flag,
		arg(VerbHome, argAxis): {
			Flag: true, Kind: connectorapi.KindString, Supported: []string{"X", "Y", "Z", "XY", "XZ", "YZ", "XYZ"},
		},
		VerbMeshBedLeveling:         flag,
		VerbDisableSteppers:         flag,
		VerbBeep:                    flag,
		VerbMove:                    flag,
		arg(VerbMove, argFeedrate):  feedrate,
		arg(VerbMove, argX):         distance(false),
		arg(VerbMove, argY):         distance(false),
		VerbMoveE:                   flag,
		arg(VerbMoveE, argFeedrate): feedrate,
		arg(VerbMoveE, argLength):   distance(true),
		VerbMoveZ:                   flag,
		arg(VerbMoveZ, argFeedrate): feedrate,
		arg(VerbMoveZ, argDistance): distance(true),
		VerbSetSpeed:                flag,
		arg(VerbSetSpeed, argSpeed): bounded(
			minPercentFactor,
			maxPercentFactor,
			connectorapi.UnitPercent,
		),
		VerbSetFlow: flag,
		arg(VerbSetFlow, argFlow): bounded(
			minPercentFactor,
			maxPercentFactor,
			connectorapi.UnitPercent,
		),
		VerbSetNozzleTemp:                           flag,
		arg(VerbSetNozzleTemp, argNozzle):           bounded(0, maxNozzleTemp, connectorapi.UnitCelsius),
		VerbSetBedTemp:                              flag,
		arg(VerbSetBedTemp, argBed):                 bounded(0, maxBedTemp, connectorapi.UnitCelsius),
		VerbLoadFilament:                            flag,
		VerbUnloadFilament:                          flag,
		VerbSendGCode:                               flag,
		arg(VerbSendGCode, argGCode):                text(maxRawGCode),
		connectorapi.VerbFileUpload:                 flag,
		connectorapi.VerbSendInfo:                   flag,
		connectorapi.VerbSendFileInfo:               flag,
		arg(connectorapi.VerbSendFileInfo, argPath): text(maxPathLength),
		connectorapi.VerbCreateFolder:               flag,
		arg(connectorapi.VerbCreateFolder, argPath): text(maxPathLength),
		connectorapi.VerbDeleteFile:                 flag,
		arg(connectorapi.VerbDeleteFile, argPath):   text(maxPathLength),
		connectorapi.VerbDeleteFolder:               flag,
		arg(connectorapi.VerbDeleteFolder, argPath): text(maxPathLength),
	}
}

// gcodeFor is the lines one plain verb becomes, as PrusaLink and the MK3
// firmware spell them. The host checked every argument against the baseline
// before Do, so a value that does not parse is the driver reached wrongly.
func gcodeFor(cmd connectorapi.Command) ([]string, error) {
	a := cmd.Args

	switch cmd.Verb {
	case VerbHome:
		if axis := a[argAxis]; axis != "" {
			return []string{"G28 " + strings.Join(strings.Split(axis, ""), " ")}, nil
		}

		return []string{"G28"}, nil
	case VerbMeshBedLeveling:
		// The MK3 levels with G80; G28 W homes without the leveling G28
		// would add.
		return []string{"G28 W", "G80"}, nil
	case VerbDisableSteppers:
		return []string{"M84"}, nil
	case VerbBeep:
		return []string{"M300 S880 P200"}, nil
	case VerbLoadFilament:
		return []string{"M701"}, nil
	case VerbUnloadFilament:
		return []string{"M702"}, nil
	case VerbSetSpeed:
		return []string{"M220 S" + a[argSpeed]}, nil
	case VerbSetFlow:
		return []string{"M221 S" + a[argFlow]}, nil
	case VerbSetNozzleTemp:
		return []string{"M104 S" + a[argNozzle]}, nil
	case VerbSetBedTemp:
		return []string{"M140 S" + a[argBed]}, nil
	case VerbMove:
		return move(a)
	case VerbMoveE:
		return []string{"M83", "G1 F" + a[argFeedrate] + " E" + a[argLength]}, nil
	case VerbMoveZ:
		return []string{"G91", "G1 F" + a[argFeedrate] + " Z" + a[argDistance], "G90"}, nil
	case VerbSendGCode:
		line, err := rawGCode(a[argGCode])
		if err != nil {
			return nil, err
		}

		return []string{line}, nil
	default:
		return nil, fmt.Errorf("einsy: %s reaches no gcode", cmd.Verb)
	}
}

func move(a map[string]string) ([]string, error) {
	var to strings.Builder

	if x := a[argX]; x != "" {
		to.WriteString(" X" + x)
	}

	if y := a[argY]; y != "" {
		to.WriteString(" Y" + y)
	}

	if to.Len() == 0 {
		return nil, connectorapi.ArgumentMissing.New("move needs x, y or both").
			With(fault.StringParam("verb", string(VerbMove)), fault.StringParam("argument", argX))
	}

	return []string{"G91", "G1 F" + a[argFeedrate] + to.String(), "G90"}, nil
}

// The gcode a payload may never carry. A D code reads and writes the Einsy's
// EEPROM and memory by address; M28 to M30 write and delete files on the
// printer's SD card past the path checks of the file verbs; M997 would flash.
// It is xbuddy's denylist, for the same reasons (ADR-20260825-z65).
//
//nolint:gochecknoglobals // a closed set, read-only.
var refusedWords = map[string]string{
	"M28":  "a file is written through the file capabilities, which check the path",
	"M29":  "a file is written through the file capabilities, which check the path",
	"M30":  "a file is deleted through the file capabilities, which check the path",
	"M997": "firmware is not flashed through this API",
}

// rawGCode holds one payload to one printable line with a word the firmware
// knows the shape of.
func rawGCode(payload string) (string, error) {
	for i := range len(payload) {
		if c := payload[i]; c < ' ' || c > '~' {
			return "", gcodeMalformed(payload, "the payload holds a byte that is not printable ASCII")
		}
	}

	line := strings.TrimSpace(payload)
	if line == "" {
		return "", gcodeMalformed(payload, "the payload is blank")
	}

	word, _, _ := strings.Cut(strings.ToUpper(line), " ")
	if word[0] == 'D' {
		return "", gcodeNotAllowed(line, "D", "a D code reads and writes memory and EEPROM by address")
	}

	if strings.IndexByte("GMT", word[0]) < 0 || len(word) < 2 {
		return "", gcodeMalformed(payload, "a command starts with G, M or T and a number")
	}

	number, _, _ := strings.Cut(word[1:], ".")
	if _, err := strconv.Atoi(number); err != nil {
		return "", gcodeMalformed(payload, "a command starts with G, M or T and a number")
	}

	if reason, refused := refusedWords[word[:1]+number]; refused {
		return "", gcodeNotAllowed(line, word, reason)
	}

	return line, nil
}

func gcodeMalformed(payload, reason string) error {
	return connectorapi.GCodeMalformed.New(reason).With(fault.StringParam("gcode", payload))
}

func gcodeNotAllowed(payload, word, reason string) error {
	return connectorapi.GCodeNotAllowed.New("this server never sends that gcode word").
		With(fault.StringParam("gcode", payload),
			fault.StringParam("word", word),
			fault.StringParam("reason", reason))
}

// refused is a command the printer would not take, in the printer's words.
// setValueRefusal is PrusaLink's SetValue checks on the speed, flow and
// temperature verbs: not while the printer is busy, waits for the user or has
// failed, and the nozzle not below minPrintingNozzleTemp during a print. It is
// empty when the verb may run.
func setValueRefusal(cmd connectorapi.Command, state connectorapi.StateName) string {
	switch cmd.Verb {
	case VerbSetSpeed, VerbSetFlow, VerbSetNozzleTemp, VerbSetBedTemp:
	default:
		return ""
	}

	switch state {
	case stateBusy, stateAttention, stateError:
		return fmt.Sprintf("Can't set the value while in %s state.", state)
	case statePrinting:
		// The host checked the argument is an integer.
		if t, err := strconv.Atoi(cmd.Args[argNozzle]); err == nil && cmd.Verb == VerbSetNozzleTemp &&
			t < minPrintingNozzleTemp {
			return fmt.Sprintf("Can't set the nozzle below %d while printing.", minPrintingNozzleTemp)
		}
	}

	return ""
}

func refused(reason string) connectorapi.Result {
	return connectorapi.Result{OK: false, FaultCode: connectorapi.CommandRefused.Code().String(), MachineReason: reason}
}
