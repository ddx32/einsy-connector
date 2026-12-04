package einsy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

const (
	vendor       = "Prusa Research"
	patchBacklog = 256
	lineBacklog  = 64

	// identifyTimeout bounds each identity question asked while connecting.
	identifyTimeout = 5 * time.Second

	// sdListTimeout bounds a listing of the card, which a full card makes
	// long.
	sdListTimeout = 60 * time.Second

	// stateChangeTimeout is how long pause, resume and stop wait for the
	// printer to say it got there, PrusaLink's STATE_CHANGE_TIMEOUT.
	stateChangeTimeout = 15 * time.Second
	maxVisited         = 64
)

// Session is one printer on one serial line.
type Session struct {
	log  *slog.Logger
	rw   io.ReadWriteCloser
	opts linkOptions
	p    *parser
	q    *queue

	identity connectorapi.Identity
	caps     connectorapi.Set
	files    *spool

	cancel context.CancelFunc
	done   chan struct{} // closed once the session ended
	wg     sync.WaitGroup
	ending sync.Once

	patchMu sync.Mutex
	patches chan connectorapi.StatePatch
	closed  bool
	dropped atomic.Uint64

	mu       sync.Mutex
	st       machine
	closers  []io.Closer // closed once the session ended
	reported connectorapi.StateName
	changed  chan struct{} // closed and replaced on every move of /state
	visited  []connectorapi.StateName
	job      *hostPrint
	sd       sdState
	sdJob    *sdPrint
	sdOpened string // the card's file the printer's menu opened

	inPowerPanic bool // INT4 came; the printer's restart is not a reason to stop
	lastReport   time.Time
	now          func() time.Time

	// resumeWindow is how long a resume waits for the print to run again
	// before it answers. See resume.
	resumeWindow time.Duration
}

// defaultResumeWindow keeps a resume inside the time the host gives one
// command, with room to spare.
const defaultResumeWindow = 15 * time.Second

var (
	_ connectorapi.Session    = (*Session)(nil)
	_ connectorapi.CountsLink = (*Session)(nil)
)

// connect builds the session over an open port: probe, queue, identity and
// the pollers. rw is closed by the session from here on, also on error.
func connect(
	ctx context.Context, rw io.ReadWriteCloser, caps connectorapi.Set, opts linkOptions, log *slog.Logger,
) (*Session, error) {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	s := &Session{
		log:     log,
		rw:      rw,
		opts:    opts,
		p:       &parser{},
		caps:    caps,
		cancel:  cancel,
		done:    make(chan struct{}),
		patches: make(chan connectorapi.StatePatch, patchBacklog),
		now:     time.Now,

		resumeWindow: defaultResumeWindow,
		changed:      make(chan struct{}),
	}

	lines := make(chan string, lineBacklog)

	s.wg.Go(func() {
		if err := readLines(runCtx, rw, lines); err != nil && !errors.Is(err, io.EOF) {
			log.DebugContext(runCtx, "einsy: the serial line ended", "err", err)
		}
	})

	info, err := probe(ctx, rw, lines)
	if err != nil {
		s.end()

		return nil, err
	}

	s.q = newQueue(rw, s.p, log, "", queueHooks{confirmed: s.instructionConfirmed, numberChanged: s.onNumberChanged})
	s.install()

	s.wg.Go(func() {
		runErr := s.q.run(runCtx, lines)
		if !errors.Is(runErr, context.Canceled) {
			log.InfoContext(runCtx, "einsy: the printer connection ended", "err", runErr)
		}

		s.end()
	})

	if err = s.identify(ctx, info); err != nil {
		s.end()

		return nil, err
	}

	s.wg.Go(func() { s.poll(runCtx) })

	return s, nil
}

// identify asks for what the probe did not say, and settles the identity,
// the spool and the first state.
func (s *Session) identify(ctx context.Context, info probed) error {
	serial := ""
	if !strings.HasPrefix(info.model, "MK2.5") {
		// PrusaLink never asks an MK2.5, whose firmware has no serial number.
		if m, ok := s.ask(ctx, "PRUSA SN", reSerial); ok && m.has("sn") {
			serial = m.group("sn")
		}
	}

	unit := serial
	if unit == "" {
		unit = "einsy:" + s.opts.path
	}

	s.identity = connectorapi.Identity{
		Vendor:   vendor,
		Model:    info.model,
		Firmware: connectorapi.NewFirmwareLabel(info.firmware),
		Serial:   serial,
		UnitUID:  unit,
	}

	folder := serial
	if folder == "" {
		folder = filepath.Base(s.opts.path)
	}

	dir := filepath.Join(s.opts.spool, folder)
	if err := ensureDir(dir); err != nil {
		return err
	}

	files, err := openSpool(dir)
	if err != nil {
		return err
	}

	s.files = files

	if s.opts.trace != "" {
		s.openTrace(ctx, folder)
	}

	nozzle := ""
	if m, ok := s.ask(ctx, "M862.1 Q", reNozzle); ok {
		nozzle = m.group("size")
	}

	s.reportStatic(info.model, nozzle)

	// Temperatures, positions and fans every two seconds, as PrusaLink asks.
	return s.run(ctx, "M155 S2 C7")
}

// openTrace starts the serial trace in the trace folder. The trace is a
// diagnostic, so a folder that cannot be written only logs a warning.
func (s *Session) openTrace(ctx context.Context, folder string) {
	if err := ensureDir(s.opts.trace); err != nil {
		s.log.WarnContext(ctx, "einsy: no serial trace", "err", err)

		return
	}

	name := filepath.Join(s.opts.trace, folder+".log")

	f, err := os.OpenFile(
		name,
		os.O_WRONLY|os.O_CREATE|os.O_APPEND,
		fileMode,
	)
	if err != nil {
		s.log.WarnContext(ctx, "einsy: no serial trace", "err", err)

		return
	}

	_ = s.q.do(ctx, func() { s.q.trace = f }) // the queue owns its trace
	s.closers = append(s.closers, f)
}

// ask sends one line and returns what its pattern captured. A printer that
// does not answer in time gives nothing.
func (s *Session) ask(ctx context.Context, line string, capture *regexpT) (match, bool) {
	ins := mustInstruction(line)
	ins.capture, ins.mandatory = capture, true

	ctx, cancel := context.WithTimeout(ctx, identifyTimeout)
	defer cancel()

	if err := s.q.enqueue(ctx, true, ins); err != nil {
		return match{}, false
	}

	if err := s.q.wait(ctx, ins); err != nil {
		return match{}, false
	}

	var got []match

	_ = s.q.do(ctx, func() { got = ins.captured }) // the queue owns captured
	if len(got) == 0 {
		return match{}, false
	}

	return got[0], true
}

// run sends lines in order, ahead of a print's own, and waits for each ok.
func (s *Session) run(ctx context.Context, lines ...string) error {
	ins := make([]*instruction, 0, len(lines))
	for _, l := range lines {
		ins = append(ins, mustInstruction(l))
	}

	if err := s.q.enqueue(ctx, true, ins...); err != nil {
		return err
	}

	for _, i := range ins {
		if err := s.q.wait(ctx, i); err != nil {
			return err
		}
	}

	return nil
}

// Identity is what the printer said it is.
func (s *Session) Identity() connectorapi.Identity { return s.identity }

// Capabilities are fixed for the life of the session.
func (s *Session) Capabilities() (connectorapi.Set, uint64) { return s.caps.Clone(), 1 }

// State is the patch stream. It closes when the session ends.
func (s *Session) State() <-chan connectorapi.StatePatch { return s.patches }

// Dropped is how many patches the host was too slow to take.
func (s *Session) Dropped() uint64 { return s.dropped.Load() }

// Refused is always zero: every line the printer sends is read or ignored.
func (*Session) Refused() uint64 { return 0 }

// Close ends the session and waits for its goroutines.
func (s *Session) Close() error {
	s.end()
	s.wg.Wait()

	for _, c := range s.closers {
		_ = c.Close() // the session is over either way
	}

	return nil
}

// end closes the port, which ends the reader and with it the queue, and
// closes the patch stream. It is safe from any goroutine and more than once.
func (s *Session) end() {
	s.ending.Do(func() {
		s.cancel()
		_ = s.rw.Close() // the session is over either way

		s.patchMu.Lock()
		s.closed = true
		close(s.patches)
		s.patchMu.Unlock()

		close(s.done)
	})
}

// report sends one patch without blocking; when the host falls behind, the
// oldest patch goes.
func (s *Session) report(path string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}

	patch := connectorapi.StatePatch{Path: path, Value: raw}

	s.patchMu.Lock()
	defer s.patchMu.Unlock()

	if s.closed {
		return
	}

	select {
	case s.patches <- patch:
		return
	default:
	}

	select {
	case <-s.patches:
		s.dropped.Add(1)
	default:
	}

	select {
	case s.patches <- patch:
	default:
		s.dropped.Add(1)
	}
}

// update changes the state machine and reports /state when it moved.
func (s *Session) update(fn func(m *machine, now time.Time)) {
	s.mu.Lock()
	fn(&s.st, s.now())
	current := s.st.current()
	moved := current != s.reported
	s.reported = current

	if moved {
		s.visited = append(s.visited, current)
		if len(s.visited) > maxVisited {
			s.visited = s.visited[1:]
		}

		close(s.changed)
		s.changed = make(chan struct{})
	}
	s.mu.Unlock()

	if moved {
		s.report(statePath, string(current))
	}
}

func (s *Session) state() connectorapi.StateName {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.st.current()
}

func (s *Session) instructionConfirmed() {
	s.update(func(m *machine, now time.Time) { m.confirmed(now) })
}

// mark is where the printer's states stand now, for waitState to look past.
type mark int

func (s *Session) mark() mark {
	s.mu.Lock()
	defer s.mu.Unlock()

	return mark(len(s.visited))
}

// waitState waits until the printer is in, or since from has passed through,
// one of want. A state passed through counts: a short print can be over
// before a resume's waiter looks.
func (s *Session) waitState(ctx context.Context, from mark, want ...connectorapi.StateName) bool {
	ctx, cancel := context.WithTimeout(ctx, stateChangeTimeout)
	defer cancel()

	for {
		s.mu.Lock()
		since := s.visited[min(int(from), len(s.visited)):]
		reached := slices.ContainsFunc(
			since,
			func(v connectorapi.StateName) bool { return slices.Contains(want, v) },
		) ||
			slices.Contains(want, s.st.current())
		changed := s.changed
		s.mu.Unlock()

		if reached {
			return true
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return false
		case <-s.done:
			return false
		}
	}
}

// Do carries out one command.
func (s *Session) Do(ctx context.Context, cmd connectorapi.Command) (connectorapi.Result, error) {
	if !s.caps.Has(cmd.Verb) {
		return connectorapi.Result{}, connectorapi.CapabilityNotSupported.
			New("the printer does not have that capability").
			With(fault.StringParam("verb", cmd.Verb.String()))
	}

	switch cmd.Verb {
	case VerbSendStateInfo, connectorapi.VerbSendInfo:
		s.update(func(*machine, time.Time) {})
		s.report(statePath, string(s.state()))

		return connectorapi.Result{OK: true}, nil
	case VerbStartPrint:
		return s.startPrint(ctx, cmd.Args[argPath])
	case VerbPausePrint:
		return s.pause(ctx)
	case VerbResumePrint:
		return s.resume(ctx)
	case VerbStopPrint:
		return s.stop(ctx)
	case VerbResetPrinter:
		return s.reset(ctx)
	case connectorapi.VerbCreateFolder:
		return connectorapi.Result{OK: true}, s.CreateFolder(ctx, cmd.Args[argPath])
	case connectorapi.VerbDeleteFile:
		return connectorapi.Result{OK: true}, s.DeleteFile(ctx, cmd.Args[argPath])
	case connectorapi.VerbDeleteFolder:
		return connectorapi.Result{OK: true}, s.DeleteFolder(ctx, cmd.Args[argPath])
	}

	if reason := setValueRefusal(cmd, s.state()); reason != "" {
		return refused(reason), nil
	}

	lines, err := gcodeFor(cmd)
	if err != nil {
		return connectorapi.Result{}, err
	}

	if cmd.Verb == VerbSendGCode {
		return s.sendGCode(ctx, lines[0])
	}

	if err = s.run(ctx, lines...); err != nil {
		return connectorapi.Result{}, fmt.Errorf("einsy: %s: %w", cmd.Verb, err)
	}

	return connectorapi.Result{OK: true}, nil
}

// sendGCode runs one raw line and reports the firmware's refusal, as
// PrusaLink's ExecuteGcode does.
func (s *Session) sendGCode(ctx context.Context, line string) (connectorapi.Result, error) {
	ins := mustInstruction(line)
	ins.capture = reRejection

	if err := s.q.enqueue(ctx, true, ins); err != nil {
		return connectorapi.Result{}, err
	}

	if err := s.q.wait(ctx, ins); err != nil {
		return connectorapi.Result{}, fmt.Errorf("einsy: gcode %q: %w", line, err)
	}

	var got []match

	_ = s.q.do(ctx, func() { got = ins.captured }) // the queue owns captured
	if len(got) > 0 {
		return refused(got[0].line), nil
	}

	return connectorapi.Result{OK: true}, nil
}

func (s *Session) pause(ctx context.Context) (connectorapi.Result, error) {
	if s.state() != statePrinting {
		return refused("Cannot pause when not printing."), nil
	}

	if job := s.currentJob(); job != nil {
		job.pause()
	}

	return s.tryUntil(ctx, "M601", statePaused)
}

func (s *Session) resume(ctx context.Context) (connectorapi.Result, error) {
	if s.state() != statePaused {
		return refused("Cannot resume when not paused."), nil
	}

	// The host print resumes when the printer says // action:resumed. M602
	// holds the printer until the nozzle is hot again, which takes a minute
	// after a power panic, and that is longer than the host gives a command.
	// So M602 is sent on the session's own time, and the resume answers once
	// the print runs or the window ends with the printer still on it. The
	// state says PRINTING when the printer gets there.
	from := s.mark()
	sent := make(chan error, 1)

	go func() {
		line, cancel := s.lifetime()
		defer cancel()

		sent <- s.run(line, "M602")
	}()

	window, cancel := context.WithTimeout(ctx, s.resumeWindow)
	defer cancel()

	if s.waitState(window, from, statePrinting) {
		return connectorapi.Result{OK: true}, nil
	}

	if err := ctx.Err(); err != nil {
		return connectorapi.Result{}, err //nolint:wrapcheck // the caller's own cancellation
	}

	select {
	case err := <-sent:
		if err != nil {
			return connectorapi.Result{}, err
		}

		// The printer took M602 and did not resume.
		return connectorapi.Result{}, connectorapi.CommandFailed.
			New("the printer did not reach the state the command asks for").
			With(fault.StringParam("machine_reason", "state is "+string(s.state())))
	default:
		return connectorapi.Result{OK: true}, nil
	}
}

// lifetime is a context that ends with the session, for a line that has to
// outlive the command that sent it.
func (s *Session) lifetime() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())

	go func() {
		select {
		case <-s.done:
			cancel()
		case <-ctx.Done():
		}
	}()

	return ctx, cancel
}

func (s *Session) stop(ctx context.Context) (connectorapi.Result, error) {
	if job := s.currentJob(); job != nil {
		job.stop()
	}

	return s.tryUntil(ctx, "M603", stateStopped, stateIdle, stateFinished)
}

// tryUntil is PrusaLink's TryUntilState: send the line, then wait for the
// printer to report the state.
func (s *Session) tryUntil(
	ctx context.Context, line string, want ...connectorapi.StateName,
) (connectorapi.Result, error) {
	from := s.mark()

	if err := s.run(ctx, line); err != nil {
		return connectorapi.Result{}, err
	}

	if !s.waitState(ctx, from, want...) {
		return connectorapi.Result{}, connectorapi.CommandFailed.
			New("the printer did not reach the state the command asks for").
			With(fault.StringParam("machine_reason", "state is "+string(s.state())))
	}

	return connectorapi.Result{OK: true}, nil
}

// reset restarts the printer through its reset line. The session ends with
// it when the printer drops off the port; the host dials again.
func (s *Session) reset(ctx context.Context) (connectorapi.Result, error) {
	if err := s.opts.reset(ctx); err != nil {
		return connectorapi.Result{}, fmt.Errorf("einsy: reset: %w", err)
	}

	return connectorapi.Result{OK: true}, nil
}

func (s *Session) currentJob() *hostPrint {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.job
}

func formatFloat(v string) any {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return nil
	}

	return f
}
