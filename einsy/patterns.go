package einsy

import "regexp"

// The printer output patterns, copied from PrusaLink's
// printer_adapter/structures/regular_expressions.py, each added with the
// code that reads it. Python's re.match anchors
// at the start only, so each pattern keeps the anchors PrusaLink wrote and
// match() below adds none. None of them needs a lookaround, so RE2 reads them
// as Python does.
var (
	reConfirmation  = regexp.MustCompile(`^(ok.*)|(Done saving file\.)$`)
	reResend        = regexp.MustCompile(`^Resend: ?(?P<cmd_number>\d+)$`)
	reM110          = regexp.MustCompile(`^(N\d+)? *M110 ?N(?P<cmd_number>-?\d*)$`)
	reBusy          = regexp.MustCompile(`^echo:busy: processing$`)
	reAttention     = regexp.MustCompile(`^echo:busy: paused for user$`)
	reHeating       = regexp.MustCompile(`^T:(?P<ntemp>\d+\.\d+) E:\d+ B:(?P<btemp>\d+\.\d+)$`)
	reHeatingHotend = regexp.MustCompile(`^T:(?P<ntemp>\d+\.\d+) E:([?]|\d+) W:([?]|\d+)$`)

	rePrinterType = regexp.MustCompile(`^(?P<code>\d{3,5})$`)
	reFirmware    = regexp.MustCompile(`^(?P<version>\d+\.\d+\.\d+-.*)$`)

	rePrinterBoot = regexp.MustCompile(`^start$`)
	reSerial      = regexp.MustCompile(`^(?P<sn>^CZPX\d{4}X\d{3}X.\d{5})|(?P<invalid>SN invalid)|(?P<gibberish>.*)$`)
	reNozzle      = regexp.MustCompile(`^(?P<size>\d\.\d+)$`)
	rePercent     = regexp.MustCompile(`^(?P<percent>\d{0,3})%$`)
	reRejection   = regexp.MustCompile(`^(?P<unknown>(echo:Unknown command: ("[^"]*"))|` +
		`(Unknown \S code: .*))|(?P<cold>echo: cold extrusion prevented)$`)

	reTemperature = regexp.MustCompile(`^T:(?P<ntemp>-?\d+\.\d+) /(?P<set_ntemp>-?\d+\.\d+)\s+` +
		`B:(?P<btemp>-?\d+\.\d+) /(?P<set_btemp>-?\d+\.\d+)\s+` +
		`T0:(-?\d+\.\d+) /(-?\d+\.\d+)\s+` +
		`@:(?P<tpwm>-?\d+)\s+` +
		`B@:(?P<bpwm>-?\d+)` +
		`( P:(?P<ptemp>-?\d+\.\d+))?` +
		`( A:(?P<atemp>-?\d+\.\d+))?$`)
	rePosition = regexp.MustCompile(`^X:(?P<x>-?\d+\.\d+) Y:(?P<y>-?\d+\.\d+) Z:(?P<z>-?\d+\.\d+) ` +
		`E:(?P<e>-?\d+\.\d+) Count X: (?P<count_x>-?\d+\.\d+) ` +
		`Y:(?P<count_y>-?\d+\.\d+) Z:(?P<count_z>-?\d+\.\d+) ` +
		`E:(?P<count_e>-?\d+\.\d+)$`)
	reFan = regexp.MustCompile(`E0:(?P<hotend_rpm>\d+) RPM PRN1:(?P<print_rpm>\d+) RPM ` +
		`E0@:(?P<hotend_power>\d+) PRN1@:(?P<print_power>\d+)`)
	rePrintInfo = regexp.MustCompile(`^(?P<mode>(SILENT)|(NORMAL)) MODE: ` +
		`Percent done: (?P<progress>-?\d+); ` +
		`[pP]rint time remaining in mins: (?P<remaining>-?\d+); ` +
		`Change in mins: (?P<change_in>-?\d+)`)

	reFileOpen   = regexp.MustCompile(`^echo:enqueing "M23 (?P<sfn>[^"]+)"$`)
	reStartPrint = regexp.MustCompile(`^echo:enqueing "M24"$`)
	rePrintDone  = regexp.MustCompile(`^Done printing file$`)
	reOpenResult = regexp.MustCompile(
		`^((?P<ok>File opened): (?P<sdn_lfn>.*) Size: (?P<size>\d+))|(?P<nok>open failed).*`,
	)
	reM27Output = regexp.MustCompile(`^(?P<sdn_lfn>/.*\..*)|(?P<no_print>Not SD printing)|` +
		`(?P<serial_paused>Print saved)|(?P<sd_paused>SD print paused)|` +
		`(?P<byte_pos>SD printing byte (?P<current>\d+)/(?P<sum>\d+))|` +
		`(?P<printing_time>(?P<hours>\d+):(?P<minutes>\d{2}))$`)

	reLFN = regexp.MustCompile(`^(?P<begin>Begin file list)|` +
		`(?P<dir_enter>DIR_ENTER: (?P<sdn>/[^ ]*/) "(?P<ldn>[^"]*)")|` +
		`(?P<file>(?P<sfn>.*\.(?P<extension>GCO|G)) ` +
		`((0x(?P<m_time>[0-9a-fA-F]+) ?)|(?P<size>\d+ ?)|` +
		`("(?P<lfn>[^"]*)") ?)*)|` +
		`(?P<dir_exit>DIR_EXIT)|` +
		`(?P<end>End file list)$`)
	reSDPresent = regexp.MustCompile(`^(?P<ok>echo:SD card ok)|` +
		`(?P<fail>(echo:SD init fail)|(Error:volume\.init failed)|(Error:openRoot failed))$`)
	reSDEjected = regexp.MustCompile(`^(echo:SD card released)$`)

	rePowerPanic = regexp.MustCompile(`^INT4$`)
	rePPRecover  = regexp.MustCompile(`^// ?action:uvlo_recovery_ready$`)
	rePPAutoRec  = regexp.MustCompile(`^// ?action:uvlo_auto_recovery_ready$`)
	reD3Output   = regexp.MustCompile(`^(?P<address>\w{2,}) {2}(?P<data>([0-9a-fA-F]{2} ?)+)$`)

	rePausePrint  = regexp.MustCompile(`^// ?action:pause$`)
	rePaused      = regexp.MustCompile(`^// ?action:paused$`)
	reResumePrint = regexp.MustCompile(`^// ?action:resume$`)
	reResumed     = regexp.MustCompile(`^// ?action:resumed$`)
	reCancel      = regexp.MustCompile(`^// ?action:cancel$`)

	// Not anchored at the start in PrusaLink either.
	reError = regexp.MustCompile(`(Error:(` +
		`(?P<kill>Printer halted\. kill\(\) called!)|` +
		`(?P<stop>Printer stopped due to errors\. Fix.*)))`)
	reAttentionReason = regexp.MustCompile(`(?P<mbl_too_high>Bed leveling failed. Sensor triggered too high)|` +
		`(?P<mbl_didnt_trigger>Bed leveling failed\. Sensor didn't trigger\. ` +
		`Debris on nozzle\? Waiting for reset\.)|` +
		`(?P<tm_error>TM: error triggered!)`)
)

// match is one line a pattern matched, with the groups that took part.
type match struct {
	re   *regexp.Regexp
	line string
	idx  []int
}

func matchLine(re *regexp.Regexp, line string) (match, bool) {
	// Python's re.match only matches at the start. The leftmost match RE2
	// finds starts at 0 whenever one there exists.
	idx := re.FindStringSubmatchIndex(line)
	if idx == nil || idx[0] != 0 {
		return match{}, false
	}

	return match{re: re, line: line, idx: idx}, true
}

// group is the text of a named group, "" when it did not take part.
func (m match) group(name string) string {
	s, _ := m.lookup(name)

	return s
}

// has tells whether a named group took part, which Python tells by None.
func (m match) has(name string) bool {
	_, ok := m.lookup(name)

	return ok
}

func (m match) lookup(name string) (string, bool) {
	i := m.re.SubexpIndex(name)
	if i < 0 || m.idx[2*i] < 0 {
		return "", false
	}

	return m.line[m.idx[2*i]:m.idx[2*i+1]], true
}
