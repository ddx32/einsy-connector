package einsy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// The constants of PrusaLink's FilePrinter and PrintStats.
const (
	printQueueSize = 4   // numbered lines enqueued ahead of the printer's ok
	statsEvery     = 100 // lines between the M73 a file without its own gets
	tailCommands   = 10  // the M73 that says 100 % goes this many lines early
	maxGCodeLine   = 64 << 10
	percentAll     = 100
)

// hostPrint is one file streamed to the printer, PrusaLink's FilePrinter
// state. Its own mutex guards it, because the printer's menu, the host's
// commands and the stream all reach it.
type hostPrint struct {
	id      int64
	path    string // storage-prefixed, such as local/part.gcode
	started time.Time

	mu        sync.Mutex
	paused    bool
	stopped   bool
	pausedAt  time.Time
	pausedFor time.Duration
	wake      chan struct{}
	halted    chan struct{} // closed by stop, so the stream gives up its waits
	halt      sync.Once

	from       int  // a power panic recovery resumes after this many gcodes; 0 starts fresh
	recovering bool // until the recovery's own pause ends
	gcode      int  // gcodes enqueued so far, PrusaLink's gcode_number
	panicked   bool // the printer lost power: stop, keep the recovery file
}

func (j *hostPrint) setGCode(n int) {
	j.mu.Lock()
	j.gcode = n
	j.mu.Unlock()
}

func (j *hostPrint) gcodeNumber() int {
	j.mu.Lock()
	defer j.mu.Unlock()

	return j.gcode
}

// powerPanic stops the stream where it is, PrusaLink's FilePrinter.power_panic.
// Nothing more is sent and the recovery file stays.
func (j *hostPrint) powerPanic() {
	j.mu.Lock()
	j.panicked = true
	j.mu.Unlock()
	j.stop()
}

func (j *hostPrint) powerPanicked() bool {
	j.mu.Lock()
	defer j.mu.Unlock()

	return j.panicked
}

func newHostPrint(p string, now time.Time) *hostPrint {
	return &hostPrint{
		id: now.Unix(), path: p, started: now, wake: make(chan struct{}, 1), halted: make(chan struct{}),
	}
}

func (j *hostPrint) pause() {
	j.mu.Lock()
	defer j.mu.Unlock()

	if !j.paused && !j.stopped {
		j.paused, j.pausedAt = true, time.Now()
	}
}

func (j *hostPrint) resume() {
	j.mu.Lock()
	if j.paused {
		j.paused = false
		j.pausedFor += time.Since(j.pausedAt)
	}
	j.mu.Unlock()
	j.nudge()
}

func (j *hostPrint) stop() {
	j.mu.Lock()
	j.stopped, j.paused = true, false
	j.mu.Unlock()
	j.halt.Do(func() { close(j.halted) })
	j.nudge()
}

// untilStopped is ctx, ended when the print is stopped. Every wait of the
// stream uses it, as PrusaLink's file printer waits only while it prints:
// the printer drops the lines it holds when it stops, and their ok never
// comes.
func (j *hostPrint) untilStopped(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)

	go func() {
		select {
		case <-j.halted:
			cancel()
		case <-ctx.Done():
		}
	}()

	return ctx, cancel
}

func (j *hostPrint) nudge() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

func (j *hostPrint) flags() (paused, stopped bool) {
	j.mu.Lock()
	defer j.mu.Unlock()

	return j.paused, j.stopped
}

// printing is how long the print has run, pauses left out.
func (j *hostPrint) printing(now time.Time) time.Duration {
	j.mu.Lock()
	defer j.mu.Unlock()

	d := now.Sub(j.started) - j.pausedFor
	if j.paused {
		d -= now.Sub(j.pausedAt)
	}

	return d
}

// waitResume blocks while the print is paused.
func (j *hostPrint) waitResume(ctx context.Context) {
	for {
		if paused, _ := j.flags(); !paused {
			return
		}

		select {
		case <-j.wake:
		case <-ctx.Done():
			return
		}
	}
}

// startPrint opens a file on the spool and streams it.
func (s *Session) startPrint(ctx context.Context, p string) (connectorapi.Result, error) {
	switch s.state() {
	case stateIdle, stateFinished, stateStopped:
	default:
		return refused("Printer is not ready to print."), nil
	}

	if storage, _, _ := strings.Cut(strings.Trim(p, "/"), "/"); storage == sdStorage {
		if err := connectorapi.RefusePathEscape(p); err != nil {
			return connectorapi.Result{}, err
		}

		if err := refuseControl(p); err != nil {
			return connectorapi.Result{}, err
		}

		return s.startSDPrint(ctx, p)
	}

	f, size, err := s.files.open(p)
	if err != nil {
		return connectorapi.Result{}, err
	}

	stats, err := scanStats(f)
	if err != nil {
		_ = f.Close() // the scan error is the one worth reporting

		return connectorapi.Result{}, err
	}

	job := newHostPrint(strings.TrimPrefix(p, "/"), s.now())
	s.removePowerPanic() // a fresh print leaves nothing to recover

	s.mu.Lock()
	busy := s.job != nil
	if !busy {
		s.job = job
	}
	s.mu.Unlock()

	if busy {
		_ = f.Close() // nothing was started

		return refused("Printer is already printing."), nil
	}

	s.update(func(m *machine, _ time.Time) { m.startPrinting() })
	// The last print's outcome and estimate are not this one's.
	s.report(connectorapi.JobOutcomePath, nil)
	s.report(connectorapi.JobTimeRemainingPath, nil)
	s.report(connectorapi.JobIDPath, job.id)
	s.report(connectorapi.JobPathPath, "/"+job.path)
	s.report(connectorapi.JobDisplayPath, path.Base(job.path))
	s.report(connectorapi.JobProgressPath, 0)

	// The stream outlives the command that started it; it ends with the
	// queue, which ends with the session.
	streamCtx := context.WithoutCancel(ctx)

	s.wg.Go(func() {
		defer func() { _ = f.Close() }() // read-only

		s.stream(streamCtx, job, f, size, stats)
	})

	return connectorapi.Result{OK: true}, nil
}

// fileStats is what PrintStats learns from the file before it prints.
type fileStats struct {
	hasM73 bool
	lines  int
}

func scanStats(f io.ReadSeeker) (fileStats, error) {
	var st fileStats

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, firstLine), maxGCodeLine)

	for sc.Scan() {
		g := gcodeOf(sc.Text())
		if g == "" {
			continue
		}

		st.lines++

		if strings.Contains(g, "M73") {
			st.hasM73 = true

			break
		}
	}

	if err := sc.Err(); err != nil {
		return st, fmt.Errorf("einsy: read the print file: %w", err)
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return st, fmt.Errorf("einsy: read the print file: %w", err)
	}

	return st, nil
}

// gcodeOf is PrusaLink's get_gcode: the line without its comment, trimmed,
// and in ASCII.
//
// ponytail: PrusaLink transliterates with unidecode; a character outside
// ASCII is dropped here, which only a comment-free M117 message would carry.
func gcodeOf(line string) string {
	code, _, _ := strings.Cut(line, ";")
	code = strings.TrimSpace(code)

	for i := range len(code) {
		if code[i] >= highHalf {
			return strings.Map(func(r rune) rune {
				if r >= highHalf {
					return -1
				}

				return r
			}, code)
		}
	}

	return code
}

// stream is FilePrinter._print: M110 and M75, then every line numbered and
// at most four ahead of the printer, M76 and M75 around a pause, and M77 at
// the end.
func (s *Session) stream(ctx context.Context, job *hostPrint, f io.Reader, size int64, stats fileStats) {
	// The stream outlives the command that started it and ends with the
	// session.
	ctx, endWithSession := context.WithCancel(ctx)
	defer endWithSession()

	go func() {
		select {
		case <-s.done:
			endWithSession()
		case <-ctx.Done():
		}
	}()

	printCtx, cancel := job.untilStopped(ctx)
	err := s.streamLines(printCtx, job, f, size, stats)

	cancel()

	if errors.Is(err, errStopped) || ctx.Err() != nil || job.powerPanicked() {
		// The session ended or the power went: the printer restarting is
		// what stops it, and a recovery picks the print up.
		s.mu.Lock()
		if s.job == job {
			s.job = nil
		}
		s.mu.Unlock()

		return
	}

	s.removePowerPanic()

	_, stopped := job.flags()
	if err != nil && !stopped {
		s.log.WarnContext(ctx, "einsy: the print stream failed", "err", err)

		stopped = true
	}

	now := s.now()

	if stopped {
		// The print's lines go first: the printer dropped the one in flight
		// when it stopped, and its ok never comes. PrusaLink's M77 does not
		// wait on it either.
		_ = s.q.do(ctx, s.q.flushPrintQueue)
		// PrusaLink's M603 leaves the heaters on when it lands while the
		// printer waits on M190 or M109 (seen on an MK3S, 2026-11-20), so the
		// heaters go off as well.
		_ = s.run(ctx, "M77", "M603", "M104 S0", "M140 S0")

		s.report(connectorapi.JobOutcomePath, connectorapi.JobCancelled)
		s.update(func(m *machine, _ time.Time) { m.stopped(now) })
	} else {
		_ = s.run(ctx, "M77") // the timer stops with the next print's M75 otherwise

		s.report(connectorapi.JobProgressPath, percentAll)
		s.report(connectorapi.JobTimeRemainingPath, 0)
		s.report(connectorapi.JobOutcomePath, connectorapi.JobFinished)
		s.update(func(m *machine, _ time.Time) { m.finished(now) })
	}

	s.mu.Lock()
	if s.job == job {
		s.job = nil
	}
	s.mu.Unlock()
}

// beginStream numbers the lines from 1 and starts the printer's timer. A
// recovery does neither: the numbers go on from the power panic.
func (s *Session) beginStream(ctx context.Context, job *hostPrint) error {
	if job.from != 0 {
		return nil
	}

	if err := s.q.enqueue(ctx, true, mustInstruction("M110 N0")); err != nil {
		return err
	}

	return s.run(ctx, "M75")
}

func (s *Session) streamLines(ctx context.Context, job *hostPrint, f io.Reader, size int64, stats fileStats) error {
	if err := s.beginStream(ctx, job); err != nil {
		return err
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, firstLine), maxGCodeLine)

	var (
		pending []*instruction
		number  int
		read    int64
		history []string // the gcodes a recovery puts back into the resend history
	)

	for sc.Scan() {
		read += int64(len(sc.Bytes())) + 1

		if err := s.holdWhilePaused(ctx, job); err != nil {
			return err
		}

		if _, stopped := job.flags(); stopped {
			return nil
		}

		g := gcodeOf(sc.Text())
		if g == "" {
			continue
		}

		number++
		job.setGCode(number)

		skip, err := s.recoveryStep(ctx, job, g, number, &history)
		if err != nil {
			return err
		}

		if skip {
			continue
		}

		if pending, err = s.sendLine(ctx, g, pending, number, job, stats, read, size); err != nil {
			return err
		}

		if strings.HasPrefix(g, "M601") || strings.HasPrefix(g, "M25") {
			job.pause()
		}
	}

	if err := sc.Err(); err != nil {
		return fmt.Errorf("einsy: read the print file: %w", err)
	}

	return nil
}

// recoveryStep is the part of a power panic recovery each gcode passes: the
// ones the printer already ran are skipped, the last hundred kept for a
// resend, and the stream pauses where it picks up.
func (s *Session) recoveryStep(
	ctx context.Context,
	job *hostPrint,
	g string,
	number int,
	history *[]string,
) (bool, error) {
	switch {
	case job.from == 0 || number > job.from+1:
		return false, nil
	case number <= job.from:
		if number > job.from-historyLength {
			*history = append(*history, g)
		}

		return true, nil
	}

	kept := append(*history, g)
	if err := s.q.do(ctx, func() { s.q.replenishHistory(kept) }); err != nil {
		return false, err
	}

	job.pause()

	if err := s.holdWhilePaused(ctx, job); err != nil {
		return false, err
	}

	// The gcode the printer stopped on is the last line of the history. On
	// resume the printer asks for it with Resend (restore_print_file_state),
	// so the stream goes on with the next one. PrusaLink sends it a second
	// time as a new line, which extrudes once more at a standstill.
	return true, nil
}

func (s *Session) holdWhilePaused(ctx context.Context, job *hostPrint) error {
	if paused, _ := job.flags(); !paused {
		return nil
	}

	job.mu.Lock()
	recovering := job.recovering
	job.recovering = false
	job.mu.Unlock()

	if !recovering {
		if err := s.run(ctx, "M76"); err != nil {
			return err
		}
	}

	job.waitResume(ctx)

	if _, stopped := job.flags(); stopped {
		return nil
	}

	return s.run(ctx, "M75")
}

// sendLine enqueues one numbered line, and the M73 a file without its own
// gets, then waits until no more than four are unconfirmed.
func (s *Session) sendLine(
	ctx context.Context, g string, pending []*instruction, number int,
	job *hostPrint, stats fileStats, read, size int64,
) ([]*instruction, error) {
	ins := mustInstruction(g)
	ins.checksum = true
	batch := []*instruction{ins}

	if !stats.hasM73 && stats.lines > 0 && (number%statsEvery == 0 || number == stats.lines-tailCommands) {
		batch = append(batch, mustInstruction(s.statsLine(job, number, stats.lines)))
	}

	if err := s.q.enqueue(ctx, true, batch...); err != nil {
		return pending, err
	}

	pending = append(pending, batch...)

	if !stats.hasM73 && size > 0 && number%statsEvery == 0 {
		s.report(connectorapi.JobProgressPath, int(read*percentAll/size))
	}

	for len(pending) > 0 {
		select {
		case <-pending[0].done:
			pending = pending[1:]

			continue
		default:
		}

		break
	}

	for len(pending) >= printQueueSize {
		if err := s.q.wait(ctx, pending[0]); err != nil {
			return pending, err
		}

		pending = pending[1:]
	}

	return pending, nil
}

// statsLine is PrintStats.get_stats as an M73 the printer shows: progress by
// lines sent, and the time left by the time each line has taken so far.
func (s *Session) statsLine(job *hostPrint, number, total int) string {
	elapsed := job.printing(s.now()).Seconds()
	remaining := int(math.Round((elapsed/float64(number)*float64(total) - elapsed) / secondsPerMinute))
	percent := int(math.Round(float64(number) / float64(total) * percentAll))

	if number == total-tailCommands {
		percent = percentAll
	}

	return fmt.Sprintf("M73 Q%d S%d C-1 P%d R%d D-1", percent, remaining, percent, remaining)
}
