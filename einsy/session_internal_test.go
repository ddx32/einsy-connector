package einsy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// rig is a session over a simulated printer, with every patch it reported.
type rig struct {
	s   *Session
	sim *simPrinter

	mu   sync.Mutex
	tree map[string]json.RawMessage
	seen []connectorapi.StatePatch
}

type pipePort struct {
	io.Reader
	io.Writer

	closers []io.Closer
}

func (p pipePort) Close() error {
	for _, c := range p.closers {
		_ = c.Close()
	}

	return nil
}

func newRig(t *testing.T) *rig {
	t.Helper()

	return newRigIn(t, t.TempDir(), nil)
}

// newRigIn connects over a fresh simulated printer, with the spool in spool
// and setup run on the printer before it answers anything.
func newRigIn(t *testing.T, spool string, setup func(*simPrinter)) *rig {
	t.Helper()

	hostR, simW := io.Pipe()
	simR, hostW := io.Pipe()

	sim := newSimPrinter(simW)
	if setup != nil {
		setup(sim)
	}

	go sim.serve(simR)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	opts := linkOptions{path: "/dev/ttySIM0", spool: spool, reset: func(context.Context) error { return nil }}
	port := pipePort{Reader: hostR, Writer: hostW, closers: []io.Closer{hostR, hostW, simW, simR}}

	s, err := connect(ctx, port, baseline(), opts, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	r := &rig{s: s, sim: sim, tree: map[string]json.RawMessage{}}

	go func() {
		for p := range s.State() {
			r.mu.Lock()
			r.tree[p.Path] = p.Value
			r.seen = append(r.seen, p)
			r.mu.Unlock()
		}
	}()

	t.Cleanup(func() { _ = s.Close() })

	return r
}

func (r *rig) value(path string) string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return string(r.tree[path])
}

// eventually waits for path to read want.
func (r *rig) eventually(t *testing.T, path, want string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if r.value(path) == want {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("%s = %s, want %s", path, r.value(path), want)
}

func (r *rig) states() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []string

	for _, p := range r.seen {
		if p.Path == statePath && (len(out) == 0 || out[len(out)-1] != string(p.Value)) {
			out = append(out, string(p.Value))
		}
	}

	return out
}

func do(t *testing.T, s *Session, verb connectorapi.Capability, args map[string]string) connectorapi.Result {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	res, err := s.Do(ctx, connectorapi.Command{Verb: verb, Args: args})
	if err != nil {
		t.Fatalf("%s: %v", verb, err)
	}

	return res
}

type content []byte

func (c content) Size() int64 { return int64(len(c)) }

func (c content) Open(_ context.Context, offset int64) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(c[min(offset, int64(len(c))):])), nil
}

func TestASessionNamesThePrinter(t *testing.T) {
	r := newRig(t)

	id := r.s.Identity()
	if id.Model != "MK3S" || id.Firmware != connectorapi.NewFirmwareLabel("3.14.1-8237") ||
		id.Serial != "CZPX0000X000X000000" ||
		id.UnitUID != id.Serial {
		t.Fatalf("identity %+v", id)
	}

	// The host lists a printer's files only for a driver that declares this.
	if caps, _ := r.s.Capabilities(); !caps.Has(connectorapi.VerbSendFileInfo) {
		t.Fatal("the files cannot be listed")
	}

	r.eventually(t, statePath, `"IDLE"`)
	r.eventually(t, "/build_volume/z", "210")
	r.eventually(t, connectorapi.ToolPath(head, connectorapi.FeatureNozzleDiameter), "0.4")
	r.eventually(t, speedPath, "100")
}

func TestAnUploadedFilePrintsNumberedAndFinishes(t *testing.T) {
	r := newRig(t)

	gcode := "; a comment\nG28 W ; home\nG1 X10 Y10\n\nG1 Z0.2\nM104 S0\n"

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	if err := r.s.Send(ctx, connectorapi.Upload{Path: "local/part.gcode", Content: content(gcode)}); err != nil {
		t.Fatal(err)
	}

	listing, err := r.s.List(ctx, "local")
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Path != "local/part.gcode" {
		t.Fatalf("listing %+v, %v", listing, err)
	}

	if res := do(t, r.s, VerbStartPrint, map[string]string{argPath: "local/part.gcode"}); !res.OK {
		t.Fatalf("start: %+v", res)
	}

	r.eventually(t, connectorapi.JobOutcomePath, `"`+connectorapi.JobFinished+`"`)

	ran := strings.Join(r.sim.ran(), "\n")
	for _, want := range []string{"M110 N0\nM75\nG28 W\nG1 X10 Y10\nG1 Z0.2\nM104 S0", "M77"} {
		if !strings.Contains(ran, want) {
			t.Fatalf("the printer ran\n%s\nwhich lacks\n%s", ran, want)
		}
	}

	if !slices.Contains(r.states(), `"FINISHED"`) {
		t.Fatalf("states %v never reached FINISHED", r.states())
	}
}

func TestAPrintPausesResumesAndStops(t *testing.T) {
	r := newRig(t)

	// Long enough to still be running when the pause lands: 400 lines of
	// 2 ms each.
	r.sim.moveTime = 2 * time.Millisecond

	var gcode strings.Builder
	for range 400 {
		gcode.WriteString("G1 X1\n")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	if err := r.s.Send(
		ctx,
		connectorapi.Upload{Path: "local/long.gcode", Content: content(gcode.String())},
	); err != nil {
		t.Fatal(err)
	}

	do(t, r.s, VerbStartPrint, map[string]string{argPath: "local/long.gcode"})

	for !slices.Contains(r.sim.ran(), "G1 X1") {
		time.Sleep(time.Millisecond)
	}

	if res := do(t, r.s, VerbPausePrint, nil); !res.OK {
		t.Fatalf("pause: %+v", res)
	}

	if res := do(t, r.s, VerbResumePrint, nil); !res.OK {
		t.Fatalf("resume: %+v", res)
	}

	if res := do(t, r.s, VerbStopPrint, nil); !res.OK {
		t.Fatalf("stop: %+v", res)
	}

	r.eventually(t, connectorapi.JobOutcomePath, `"`+connectorapi.JobCancelled+`"`)

	// A second print starts with no outcome.
	r.sim.moveTime = 0
	do(t, r.s, VerbStartPrint, map[string]string{argPath: "local/long.gcode"})
	r.eventually(t, connectorapi.JobOutcomePath, `"`+connectorapi.JobFinished+`"`)

	r.mu.Lock()
	cleared := false
	for _, p := range r.seen {
		if p.Path == connectorapi.JobOutcomePath && string(p.Value) == "null" {
			cleared = true
		}
	}
	r.mu.Unlock()

	if !cleared {
		t.Fatal("the second print kept the first one's outcome")
	}

	ran := strings.Join(r.sim.ran(), "\n")
	for _, want := range []string{"M601", "M76", "M602", "M75", "M603", "M104 S0\nM140 S0"} {
		if !strings.Contains(ran, want) {
			t.Fatalf("the printer never ran %q:\n%s", want, ran)
		}
	}
}

func TestPauseIsRefusedWhenNotPrinting(t *testing.T) {
	r := newRig(t)

	if res := do(t, r.s, VerbPausePrint, nil); res.OK || res.MachineReason == "" {
		t.Fatalf("pause while idle: %+v", res)
	}
}

func TestRawGCodeKeepsToOneSafeLine(t *testing.T) {
	for payload, ok := range map[string]bool{
		"G28":           true,
		"M117 Hello":    true,
		"D3 Ax0D05 C4":  false,
		"M28 evil.g":    false,
		"G28\nM112":     false,
		"hello":         false,
		"M997":          false,
		"  M104 S200  ": true,
	} {
		if _, err := rawGCode(payload); (err == nil) != ok {
			t.Errorf("rawGCode(%q) err = %v, want ok %v", payload, err, ok)
		}
	}
}

// The lines an MK3S sent PrusaLink during an idle minute, a PETG print with
// a pause, and a print stopped while heating, read through the session's
// handlers.
func TestTheRecordedMK3STranscriptReads(t *testing.T) {
	raw, err := os.ReadFile("testdata/mk3s-ttyAMA0-petg.txt")
	if err != nil {
		t.Fatal(err)
	}

	s := &Session{
		p:       &parser{},
		patches: make(chan connectorapi.StatePatch, 1<<16),
		done:    make(chan struct{}),
		changed: make(chan struct{}),
		now:     time.Now,
		log:     slog.New(slog.DiscardHandler),
	}
	s.install()

	for line := range strings.Lines(string(raw)) {
		if _, said, ok := strings.Cut(line, " < "); ok {
			s.p.decide(strings.TrimRight(said, "\n"))
		}
	}
	close(s.patches)

	var (
		nozzle, bed float64
		states      []string
	)

	for p := range s.patches {
		var v float64

		switch p.Path {
		case connectorapi.ToolPath(head, connectorapi.NozzleTemp):
			_ = json.Unmarshal(p.Value, &v)
			nozzle = max(nozzle, v)
		case bedPath:
			_ = json.Unmarshal(p.Value, &v)
			bed = max(bed, v)
		case statePath:
			states = append(states, string(p.Value))
		}
	}

	if nozzle < 235 || nozzle > 250 || bed < 83 || bed > 90 {
		t.Fatalf("the hottest readings were nozzle %.1f and bed %.1f, want PETG's 240 and 85", nozzle, bed)
	}

	for _, want := range []string{`"BUSY"`, `"PAUSED"`, `"STOPPED"`} {
		if !slices.Contains(states, want) {
			t.Errorf("the states read %v lack %s", states, want)
		}
	}
}

// A printer that drops the lines it holds when it stops, and answers none of
// them, still gets the end of a stopped print at once: the flush, M77, M603
// and both heaters off.
func TestAStopDoesNotWaitOnLinesThePrinterDropped(t *testing.T) {
	r := newRig(t)
	r.sim.moveTime = 2 * time.Millisecond

	var gcode strings.Builder
	for range 400 {
		gcode.WriteString("G1 X1\n")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	if err := r.s.Send(
		ctx,
		connectorapi.Upload{Path: "local/long.gcode", Content: content(gcode.String())},
	); err != nil {
		t.Fatal(err)
	}

	do(t, r.s, VerbStartPrint, map[string]string{argPath: "local/long.gcode"})

	for !slices.Contains(r.sim.ran(), "G1 X1") {
		time.Sleep(time.Millisecond)
	}

	r.sim.mu.Lock()
	r.sim.dropAll = true
	r.sim.mu.Unlock()

	do(t, r.s, VerbStopPrint, nil)

	start := time.Now()
	r.eventually(t, connectorapi.JobOutcomePath, `"`+connectorapi.JobCancelled+`"`)

	if waited := time.Since(start); waited > 5*time.Second {
		t.Fatalf("the stream took %s to end after the stop", waited)
	}

	ran := strings.Join(r.sim.ran(), "\n")
	if !strings.Contains(ran, "M104 S0\nM140 S0") {
		t.Fatalf("the heaters were not switched off:\n%s", ran)
	}
}

func TestTheSDCardListsByLongNameAndPrintsByShort(t *testing.T) {
	r := newRig(t)

	r.sim.mu.Lock()
	r.sim.answers["M20 LT"] = []string{
		"Begin file list",
		`PART~1.GCO 1234 0x5a6b7c8d "part one.gcode"`,
		`DIR_ENTER: /MODELS~1/ "Models folder"`,
		`/MODELS~1/BRACKE~1.GCO 99 0x5a6b7c8d "bracket.gcode"`,
		"DIR_EXIT",
		"End file list",
	}
	r.sim.answers["M23 /models~1/bracke~1.gco"] = []string{
		"File opened: /models~1/bracke~1.gco Size: 99",
		"File selected",
	}
	r.sim.answers["M27 P"] = []string{"/models~1/bracke~1.gco", "SD printing byte 50/99", "0:12"}
	r.sim.after["M24"] = []string{"Done printing file"}
	r.sim.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var root connectorapi.Listing

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if root, _ = r.s.List(ctx, "sd"); len(root.Entries) == 2 {
			break
		}
	}

	if len(root.Entries) != 2 || root.Entries[0].Name != "part one.gcode" || root.Entries[0].Size != 1234 ||
		!root.Entries[1].Folder || root.Entries[1].Path != "sd/Models folder" {
		t.Fatalf("the card's root lists %+v", root.Entries)
	}

	inside, err := r.s.List(ctx, "sd/Models folder")
	if err != nil || len(inside.Entries) != 1 || inside.Entries[0].Path != "sd/Models folder/bracket.gcode" {
		t.Fatalf("the folder lists %+v, %v", inside.Entries, err)
	}

	storages, _ := r.s.Storages(ctx)
	if len(storages) != 2 || storages[1].Name != sdStorage || !storages[1].ReadOnly {
		t.Fatalf("storages %+v", storages)
	}

	if res := do(t, r.s, VerbStartPrint, map[string]string{argPath: "sd/Models folder/bracket.gcode"}); !res.OK {
		t.Fatalf("start: %+v", res)
	}

	r.eventually(t, connectorapi.JobOutcomePath, `"`+connectorapi.JobFinished+`"`)
	r.eventually(t, connectorapi.JobPathPath, `"/sd/Models folder/bracket.gcode"`)

	ran := strings.Join(r.sim.ran(), "\n")
	if !strings.Contains(ran, "M23 /models~1/bracke~1.gco\nM24") {
		t.Fatalf("the printer ran\n%s", ran)
	}
}

func TestACardPathWithAControlCharacterIsRefused(t *testing.T) {
	r := newRig(t)

	for _, p := range []string{"sd/a.gco\nD3 Ax0D05 C4 X00", "sd/a.gco\rM28 evil.g", "sd/a\x00.gco", "sd/a\x7f.gco"} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		res, err := r.s.Do(ctx, connectorapi.Command{Verb: VerbStartPrint, Args: map[string]string{argPath: p}})

		cancel()

		if err == nil || res.OK {
			t.Errorf("start %q: %+v, %v", p, res, err)
		}
	}

	for _, line := range r.sim.ran() {
		if strings.HasPrefix(line, "M23") {
			t.Fatalf("the printer was sent %q", line)
		}
	}
}

func TestAFATTimeReadsAsPrusaLinkReadsIt(t *testing.T) {
	// PrusaLink's doctest: 0x66a4d55 is 1983-03-10 09:42:42.
	if got := fatTime(0x66a4d55); !got.Equal(time.Date(1983, 3, 10, 9, 42, 42, 0, time.UTC)) {
		t.Fatalf("fatTime = %s", got)
	}
}

func longFile(lines int) content {
	var gcode strings.Builder
	for i := range lines {
		fmt.Fprintf(&gcode, "G1 X%d\n", i+1)
	}

	return content(gcode.String())
}

// A power panic mid-print stops the stream and keeps the file that says where
// the print was; a new session over the same spool picks the print up from
// the line the printer's EEPROM names, and goes on with the next one.
func TestAPowerPanicIsRecoveredFromTheLineThePrinterSaved(t *testing.T) {
	spool := t.TempDir()
	r := newRigIn(t, spool, func(sim *simPrinter) { sim.moveTime = 2 * time.Millisecond })

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	if err := r.s.Send(ctx, connectorapi.Upload{Path: "local/long.gcode", Content: longFile(400)}); err != nil {
		t.Fatal(err)
	}

	do(t, r.s, VerbStartPrint, map[string]string{argPath: "local/long.gcode"})

	for !slices.Contains(r.sim.ran(), "G1 X60") {
		time.Sleep(time.Millisecond)
	}

	r.sim.say("INT4")
	r.eventually(t, statePath, `"PAUSED"`)

	ran := len(r.sim.ran())
	time.Sleep(100 * time.Millisecond)

	if more := len(r.sim.ran()) - ran; more > printQueueSize {
		t.Fatalf("the stream sent %d more lines after INT4", more)
	}

	raw, err := os.ReadFile(ppFile(spool, "/dev/ttySIM0"))
	if err != nil {
		t.Fatal(err)
	}

	var saved ppData
	if err = json.Unmarshal(raw, &saved); err != nil || saved.FilePath != "local/long.gcode" ||
		saved.MessageNumber != 0 || saved.GCodeNumber != 1 {
		t.Fatalf("the power panic file holds %s, %v", raw, err)
	}

	_ = r.s.Close()

	// The printer comes back with line 50 saved as the one to run next, and
	// asks for the host on the next M79. On resume it asks for line 50 again,
	// as restore_print_file_state does.
	again := newRigIn(t, spool, func(sim *simPrinter) {
		sim.answers["D3 Ax0F91 C4"] = []string{"D3 - Read/Write EEPROM", "000f91  32 00 00 00"}
		sim.after[`M79 S"PL"`] = []string{"//action:uvlo_recovery_ready"}
		sim.after["M602"] = []string{"Resend: 50", "//action:resumed"}
		sim.last = 49
		// M602 holds the printer while the nozzle heats again, longer than
		// the resume waits.
		sim.holds = map[string]time.Duration{"M602": time.Second}
	})
	again.s.resumeWindow = 100 * time.Millisecond

	again.eventually(t, connectorapi.JobPathPath, `"/local/long.gcode"`)
	again.eventually(t, statePath, `"PAUSED"`)

	asked := time.Now()

	if res := do(t, again.s, VerbResumePrint, nil); !res.OK {
		t.Fatalf("resume: %+v", res)
	}

	// The resume answers while the printer still heats, and does not wait
	// for M602 to finish.
	if took := time.Since(asked); took > 900*time.Millisecond {
		t.Fatalf("the resume waited %s for a printer that was still heating", took)
	}

	again.eventually(t, connectorapi.JobOutcomePath, `"`+connectorapi.JobFinished+`"`)

	got := again.sim.received()
	first := slices.IndexFunc(got, func(l string) bool { return strings.HasPrefix(l, "N") })

	if first < 0 || !strings.HasPrefix(got[first], "N50 ") {
		t.Fatalf("the recovery's first line is %q, want line 50 from the history", got[max(first, 0)])
	}

	// Each gcode goes out once: the one the printer stopped on comes back
	// through Resend, and the stream goes on with the next.
	numbered := slices.DeleteFunc(slices.Clone(got[first:]), func(l string) bool { return !strings.HasPrefix(l, "N") })
	body := func(l string) string { return l[strings.IndexByte(l, ' '):strings.LastIndexByte(l, '*')] }

	if len(numbered) < 2 || body(numbered[0]) == body(numbered[1]) {
		t.Fatalf("the recovery sent one gcode twice: %q", numbered[:min(len(numbered), 2)])
	}

	if _, err = os.Stat(ppFile(spool, "/dev/ttySIM0")); !os.IsNotExist(err) {
		t.Fatalf("the finished print left its power panic file: %v", err)
	}
}

func TestTheMK3WithTheMMUOnSinceFirmware313IsAnMK3(t *testing.T) {
	var p probed
	if err := p.read("30300"); err != nil || p.model != "MK3" {
		t.Fatalf("type 30300 reads as %q, %v", p.model, err)
	}
}

func TestAnInvalidPowerPanicFileIsDeletedAndNotWaitedOut(t *testing.T) {
	for _, raw := range []string{"", "{trunc", "null", "{}", "[1]"} {
		file := t.TempDir() + "/pp.json"
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}

		took := time.Now()
		if err := waitAfterPowerPanic(t.Context(), file, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}

		if time.Since(took) > time.Second {
			t.Errorf("%q was waited out", raw)
		}

		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("%q was kept: %v", raw, err)
		}
	}
}

func TestAPowerPanicFileIsReplacedWhole(t *testing.T) {
	r := newRig(t)
	r.s.writePowerPanic(ppData{FilePath: "local/a.gcode"})
	r.s.writePowerPanic(ppData{FilePath: "local/b.gcode"})

	file := ppFile(r.s.opts.spool, r.s.opts.path)
	if data, err := readPowerPanic(file); err != nil || data.FilePath != "local/b.gcode" {
		t.Fatalf("the file holds %+v, %v", data, err)
	}

	if _, err := os.Stat(file + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("the write left its temporary file: %v", err)
	}
}

func TestSetValueIsRefusedAsPrusaLinkRefusesIt(t *testing.T) {
	nozzle := func(v string) connectorapi.Command {
		return connectorapi.Command{Verb: VerbSetNozzleTemp, Args: map[string]string{argNozzle: v}}
	}
	speed := connectorapi.Command{Verb: VerbSetSpeed, Args: map[string]string{argSpeed: "100"}}
	home := connectorapi.Command{Verb: VerbHome}

	for _, c := range []struct {
		cmd    connectorapi.Command
		state  connectorapi.StateName
		refuse bool
	}{
		{nozzle("150"), statePrinting, true},
		{nozzle("170"), statePrinting, false},
		{nozzle("0"), stateIdle, false},
		{nozzle("0"), statePaused, false},
		{speed, statePrinting, false},
		{speed, stateBusy, true},
		{speed, stateAttention, true},
		{speed, stateError, true},
		{home, stateBusy, false}, // not a set-value verb
	} {
		if got := setValueRefusal(c.cmd, c.state); (got != "") != c.refuse {
			t.Errorf("%s %v in %s: %q, want refused %v", c.cmd.Verb, c.cmd.Args, c.state, got, c.refuse)
		}
	}
}
