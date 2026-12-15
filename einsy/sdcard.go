package einsy

import (
	"context"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// The printer's own SD card, PrusaLink's SDCard and FileTreeParser. Paths on
// it are long names under /sd, as the files page shows them; the printer is
// told the short name.
const (
	sdStorage     = "sd"
	maxNameLength = 52 // PrusaLink's MAX_FILENAME_LENGTH
)

// sfnExtensions are the long extensions of the short ones M20 LT lists.
//
//nolint:gochecknoglobals // a lookup table, read-only.
var sfnExtensions = map[string]string{"GCO": "gcode", "G": "g", "GC": "gc"}

// sdState is what the session knows of the card. The session's mutex guards
// it.
type sdState struct {
	mu sync.Mutex

	known       bool // a listing or M21 said whether there is a card
	present     bool
	stale       bool // read the listing again when the printer is idle
	expectingOK bool // the next "SD card ok" answers our own M21

	dirs     map[string][]connectorapi.File // by long path, "" for the root
	lfnToSFN map[string]string              // /long/path.gcode to /short/path.gco
	sfnToLFN map[string]string
}

// sdPrint is a print the printer runs from its card.
type sdPrint struct {
	id   int64
	path string // storage-prefixed, such as sd/part.gcode
}

// treeOf is FileTreeParser over the lines M20 LT captured.
func treeOf(lines []match) (dirs map[string][]connectorapi.File, lfnToSFN, sfnToLFN map[string]string) {
	dirs = map[string][]connectorapi.File{"": nil}
	lfnToSFN, sfnToLFN = map[string]string{}, map[string]string{}

	if len(lines) < 2 || !lines[0].has("begin") || !lines[len(lines)-1].has("end") {
		return dirs, lfnToSFN, sfnToLFN
	}

	dir := ""

	for _, m := range lines[1 : len(lines)-1] {
		switch {
		case m.has("dir_enter"):
			name := m.group("ldn")
			short := path.Base(strings.TrimSuffix(m.group("sdn"), "/"))

			if len(name) >= maxNameLength {
				name = short + " - (" + name + ")"
			}

			dirs[dir] = append(dirs[dir], connectorapi.File{
				Path: sdStorage + dir + "/" + name, Name: name, Folder: true, ReadOnly: true,
			})
			dir += "/" + name
			dirs[dir] = dirs[dir][:0:0]
		case m.has("dir_exit"):
			dir = path.Dir(dir)
			if dir == "/" || dir == "." {
				dir = ""
			}
		case m.has("file") && m.has("lfn"):
			sdFile(m, dir, dirs, lfnToSFN, sfnToLFN)
		}
	}

	return dirs, lfnToSFN, sfnToLFN
}

func sdFile(m match, dir string, dirs map[string][]connectorapi.File, lfnToSFN, sfnToLFN map[string]string) {
	short := strings.ToLower(m.group("sfn"))
	if !strings.HasPrefix(short, "/") {
		short = "/" + short
	}

	name := m.group("lfn")
	if len(name) >= maxNameLength {
		name = path.Base(short) + " - (" + name + ")." + sfnExtensions[m.group("extension")]
	}

	long := dir + "/" + name
	lfnToSFN[long] = short
	sfnToLFN[short] = long

	f := connectorapi.File{Path: sdStorage + long, Name: name, ReadOnly: true}

	if size, err := strconv.ParseInt(strings.TrimSpace(m.group("size")), 10, 64); err == nil {
		f.Size = size
	}

	if raw, err := strconv.ParseUint(strings.TrimSpace(m.group("m_time")), 16, 32); err == nil {
		f.Modified = fatTime(uint32(raw)).Unix()
	}

	dirs[dir] = append(dirs[dir], f)
}

// fatTime reads a FAT date and time, PrusaLink's fat_datetime_to_tuple.
func fatTime(v uint32) time.Time {
	const (
		fatEpoch    = 1980
		twoSeconds  = 2
		yearShift   = 25
		monthShift  = 21
		dayShift    = 16
		hourShift   = 11
		minuteShift = 5
		sevenBits   = 0x7f
		sixBits     = 0x3f
		fiveBits    = 0x1f
		fourBits    = 0xf
	)

	return time.Date(
		fatEpoch+int(v>>yearShift&sevenBits), time.Month(v>>monthShift&fourBits), int(v>>dayShift&fiveBits),
		int(v>>hourShift&fiveBits), int(v>>minuteShift&sixBits), int(v&fiveBits)*twoSeconds, 0, time.UTC)
}

// refreshSD reads the card's listing, PrusaLink's SDCard.update: only while
// the printer is idle, and with M21 to settle whether a card is there when
// the listing is empty and nobody knows.
func (s *Session) refreshSD(ctx context.Context) {
	if s.state() != stateIdle {
		return
	}

	s.sd.mu.Lock()
	stale := s.sd.stale || !s.sd.known
	s.sd.stale = false
	s.sd.mu.Unlock()

	if !stale {
		return
	}

	lines := s.askAll(ctx, "M20 LT", reLFN)
	dirs, l2s, s2l := treeOf(lines)

	s.sd.mu.Lock()
	s.sd.dirs, s.sd.lfnToSFN, s.sd.sfnToLFN = dirs, l2s, s2l
	decided := len(dirs[""]) > 0
	if decided {
		s.sd.known, s.sd.present = true, true
	}
	s.sd.expectingOK = !decided
	s.sd.mu.Unlock()

	if decided {
		return
	}

	m, ok := s.ask(ctx, "M21", reSDPresent)

	s.sd.mu.Lock()
	s.sd.expectingOK = false
	if ok {
		s.sd.known, s.sd.present = true, m.has("ok")
	}
	s.sd.mu.Unlock()
}

// onSDPresent is an SD card the printer just found. Our own M21 expects it;
// any other is a card somebody put in.
func (s *Session) onSDPresent(m match) {
	if !m.has("ok") {
		return
	}

	s.sd.mu.Lock()
	defer s.sd.mu.Unlock()

	if s.sd.expectingOK {
		s.sd.expectingOK = false

		return
	}

	s.sd.stale = true
}

func (s *Session) onSDEjected(match) {
	s.sd.mu.Lock()
	defer s.sd.mu.Unlock()

	s.sd.known, s.sd.present, s.sd.stale = true, false, true
	s.sd.dirs = map[string][]connectorapi.File{"": nil}
}

func (s *Session) sdPresent() bool {
	s.sd.mu.Lock()
	defer s.sd.mu.Unlock()

	return s.sd.present
}

func (s *Session) listSD(p string) (connectorapi.Listing, error) {
	dir := strings.TrimSuffix(strings.TrimPrefix(strings.Trim(p, "/"), sdStorage), "/")

	s.sd.mu.Lock()
	defer s.sd.mu.Unlock()

	if !s.sd.present {
		return connectorapi.Listing{}, listingRefused(p, errNoCard)
	}

	if entries, ok := s.sd.dirs[dir]; ok {
		return connectorapi.Listing{
			Directory: connectorapi.File{
				Path:     sdStorage + dir,
				Name:     path.Base(sdStorage + dir),
				Folder:   true,
				ReadOnly: true,
			},
			Entries: append([]connectorapi.File(nil), entries...),
		}, nil
	}

	for _, f := range s.sd.dirs[path.Dir(dir)] {
		if f.Path == sdStorage+dir {
			return connectorapi.Listing{Directory: f}, nil
		}
	}

	return connectorapi.Listing{}, listingRefused(p, errNoSuchFile)
}

// refuseControl refuses a card path with a control character. The path goes
// out in the M23 line, where a newline would end the instruction and a CR
// would end it on the printer, so whatever came after would run as a line of
// its own, past the words rawGCode refuses.
func refuseControl(p string) error {
	for i := range len(p) {
		if c := p[i]; c < ' ' || c == 0x7f {
			return connectorapi.PathNotAllowed.New("the path holds a control character").
				With(fault.StringParam("path", p))
		}
	}

	return nil
}

// startSDPrint is StartPrint for a file on the card: M23 with the short
// name, lower case, then M24.
func (s *Session) startSDPrint(ctx context.Context, p string) (connectorapi.Result, error) {
	long := "/" + strings.TrimPrefix(strings.Trim(p, "/"), sdStorage+"/")

	s.sd.mu.Lock()
	short, ok := s.sd.lfnToSFN[long]
	s.sd.mu.Unlock()

	if !ok {
		short = long // perhaps it was the short name already, as PrusaLink hopes
	}

	m, opened := s.ask(ctx, "M23 "+strings.ToLower(short), reOpenResult)
	if !opened || !m.has("ok") {
		return connectorapi.Result{}, connectorapi.CommandFailed.
			New("the printer could not open the file").
			With(fault.StringParam("machine_reason", "Wrong file name, or bad file. File name: "+short))
	}

	s.beginSDPrint(sdStorage + long)

	if err := s.run(ctx, "M24"); err != nil {
		return connectorapi.Result{}, err
	}

	return connectorapi.Result{OK: true}, nil
}

// beginSDPrint names the print the card runs, whoever started it.
func (s *Session) beginSDPrint(p string) {
	job := &sdPrint{id: s.now().Unix(), path: p}

	s.mu.Lock()
	s.sdJob = job
	s.mu.Unlock()

	s.update(func(m *machine, _ time.Time) { m.startPrinting() })
	s.report(connectorapi.JobOutcomePath, nil)
	s.report(connectorapi.JobTimeRemainingPath, nil)
	s.report(connectorapi.JobIDPath, job.id)
	s.report(connectorapi.JobPathPath, "/"+job.path)
	s.report(connectorapi.JobDisplayPath, path.Base(job.path))
	s.report(connectorapi.JobProgressPath, 0)
}

// onFileOpen is a print the printer's own menu opened: echo:enqueing "M23 x".
func (s *Session) onFileOpen(m match) {
	short := strings.ToLower(m.group("sfn"))
	if !strings.HasPrefix(short, "/") {
		short = "/" + short
	}

	s.sd.mu.Lock()
	long, ok := s.sd.sfnToLFN[short]
	s.sd.mu.Unlock()

	if !ok {
		long = short
	}

	s.mu.Lock()
	s.sdOpened = sdStorage + long
	s.mu.Unlock()
}

// onSDStart is the printer's menu starting the file it opened.
func (s *Session) onSDStart(match) {
	s.mu.Lock()
	opened := s.sdOpened
	ours := s.sdJob != nil
	s.mu.Unlock()

	if ours || opened == "" {
		s.update(func(m *machine, _ time.Time) { m.startPrinting() })

		return
	}

	s.beginSDPrint(opened)
}

// onSDDone is the card's print ending on its own.
func (s *Session) onSDDone(match) {
	s.endSDPrint(connectorapi.JobFinished)
	s.update(func(m *machine, now time.Time) { m.finished(now) })
}

func (s *Session) endSDPrint(outcome connectorapi.JobOutcome) {
	s.mu.Lock()
	job := s.sdJob
	s.sdJob, s.sdOpened = nil, ""
	s.mu.Unlock()

	if job == nil {
		return
	}

	if outcome == connectorapi.JobFinished {
		s.report(connectorapi.JobProgressPath, percentAll)
		s.report(connectorapi.JobTimeRemainingPath, 0)
	}

	s.report(connectorapi.JobOutcomePath, outcome)

	s.sd.mu.Lock()
	s.sd.stale = true
	s.sd.mu.Unlock()
}

// pollSD is M27 P while the card prints: the byte position is the progress,
// and the printer's own timer the time printing.
func (s *Session) pollSD(ctx context.Context) {
	s.mu.Lock()
	printing := s.sdJob != nil
	s.mu.Unlock()

	if !printing {
		return
	}

	for _, m := range s.askAll(ctx, "M27 P", reM27Output) {
		switch {
		case m.has("byte_pos"):
			current, _ := strconv.ParseInt(m.group("current"), 10, 64) // digits only
			total, _ := strconv.ParseInt(m.group("sum"), 10, 64)       // digits only

			if total > 0 {
				s.report(connectorapi.JobProgressPath, int(current*percentAll/total))
			}
		case m.has("printing_time"):
			hours, _ := strconv.Atoi(m.group("hours"))     // digits only
			minutes, _ := strconv.Atoi(m.group("minutes")) // digits only

			s.report(connectorapi.JobTimePrintingPath, (hours*secondsPerMinute+minutes)*secondsPerMinute)
		}
	}
}

// askAll sends one line and returns every line its pattern captured.
func (s *Session) askAll(ctx context.Context, line string, capture *regexpT) []match {
	ins := mustInstruction(line)
	ins.capture, ins.mandatory = capture, true

	ctx, cancel := context.WithTimeout(ctx, sdListTimeout)
	defer cancel()

	if err := s.q.enqueue(ctx, true, ins); err != nil {
		return nil
	}

	if err := s.q.wait(ctx, ins); err != nil {
		return nil
	}

	var got []match

	_ = s.q.do(ctx, func() { got = ins.captured }) // the queue owns captured

	return got
}
