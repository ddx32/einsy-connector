package einsy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"
)

// The constants of PrusaLink's SerialQueue and MonitoredSerialQueue.
const (
	historyLength  = 100 // lines kept for a resend
	maxLineNumber  = math.MaxInt32
	rxSize         = 128 // the printer's input buffer, in bytes
	stallTimeout   = 25 * time.Second
	stallInterval  = 1 * time.Second
	stallsToGiveUp = 3
	readTimeout    = 2 * time.Second
)

var (
	// errStuck ends the queue when three stalls in a row went unanswered,
	// where PrusaLink closes the port and reopens it.
	errStuck = errors.New("einsy: the printer stopped answering")

	// errStopped is what a call gets once the queue no longer runs.
	errStopped = errors.New("einsy: the serial queue stopped")
)

// queueHooks are what PrusaLink sent as blinker signals. They run on the
// queue's goroutine and must not block it.
type queueHooks struct {
	failed        func()    // serial_queue_failed: a resend could not be served
	confirmed     func()    // instruction_confirmed_signal
	numberChanged func(int) // message_number_changed: an M110 went out
}

// queue sends instructions to the printer one at a time and waits for each
// ok, PrusaLink's MonitoredSerialQueue. Everything below the inputs belongs
// to the goroutine in run.
type queue struct {
	w     io.Writer
	p     *parser
	log   *slog.Logger
	hooks queueHooks
	now   func() time.Time

	trace io.Writer // every line both ways, unsampled; nil writes none

	in      chan func()
	stopped chan struct{}

	normal   []*instruction // oldest first
	priority []*instruction // oldest first
	recovery []*instruction // in the order they go out
	rxYeet   *instruction   // the line the printer lost, sent again first
	m110Slot *instruction   // the M400 an M110 waits behind
	current  *instruction

	number           int
	history          []*instruction
	failed           bool
	blocked          bool
	workedAroundM110 bool

	planner   *planner
	lastEvent time.Time
	stuck     int
}

func newQueue(w io.Writer, p *parser, log *slog.Logger, plannerPath string, hooks queueHooks) *queue {
	q := &queue{
		w:       w,
		p:       p,
		log:     log,
		hooks:   hooks,
		now:     time.Now,
		in:      make(chan func()),
		stopped: make(chan struct{}),
		planner: newPlanner(plannerPath),
	}

	p.add(reConfirmation, math.Inf(1), func(match) { q.confirmed(false) })
	p.add(reResend, 0, q.resendRequested)

	renew := func(match) { q.renewTimeout(true) }
	p.add(reBusy, 0, renew)
	p.add(reAttention, 0, renew)
	p.add(reHeating, 0, renew)
	p.add(reHeatingHotend, 0, renew)

	return q
}

// run owns the queue until ctx ends, lines closes, a write fails or the
// printer stops answering. Every line goes through the parser here, so the
// queue's own handlers run on this goroutine. A line PrusaLink's two second
// read timeout would have produced as "" is produced here too: a capture of
// ".*" takes it.
func (q *queue) run(ctx context.Context, lines <-chan string) error {
	defer close(q.stopped)

	defer func() {
		if err := q.planner.save(); err != nil {
			q.log.WarnContext(ctx, "einsy: could not keep the planner threshold", "err", err)
		}
	}()

	q.lastEvent = q.now()

	stall := time.NewTicker(stallInterval)
	defer stall.Stop()

	idle := time.NewTimer(readTimeout)
	defer idle.Stop()

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("einsy: serial queue: %w", ctx.Err())
		case line, ok := <-lines:
			if !ok {
				return errStopped
			}

			idle.Reset(readTimeout)
			q.traced("<", line)
			q.p.decide(line)
		case <-idle.C:
			idle.Reset(readTimeout)
			q.p.decide("")
		case fn := <-q.in:
			fn()
		case <-stall.C:
			if err := q.checkStall(); err != nil {
				return err
			}
		}

		if err := q.trySend(); err != nil {
			return err
		}
	}
}

// traced writes one line of the serial trace, in the shape of the recorded
// transcripts in testdata: milliseconds, direction, line. A failed write
// drops the trace and nothing else.
func (q *queue) traced(direction, line string) {
	if q.trace == nil {
		return
	}

	if _, err := fmt.Fprintf(q.trace, "%s %s %s\n", q.now().Format("15:04:05.000"), direction, line); err != nil {
		q.trace = nil
	}
}

// do runs fn on the queue's goroutine and returns once it ran.
func (q *queue) do(ctx context.Context, fn func()) error {
	ran := make(chan struct{})
	wrapped := func() {
		defer close(ran)
		fn()
	}

	select {
	case q.in <- wrapped:
		<-ran

		return nil
	case <-q.stopped:
		return errStopped
	case <-ctx.Done():
		return fmt.Errorf("einsy: serial queue: %w", ctx.Err())
	}
}

// enqueue adds instructions, to the priority queue when front is set.
func (q *queue) enqueue(ctx context.Context, front bool, ins ...*instruction) error {
	return q.do(ctx, func() {
		if front {
			q.priority = append(q.priority, ins...)
		} else {
			q.normal = append(q.normal, ins...)
		}
	})
}

// wait blocks until the printer confirmed ins or the queue gave up on it.
func (q *queue) wait(ctx context.Context, ins *instruction) error {
	select {
	case <-ins.done:
		return nil
	case <-q.stopped:
		return errStopped
	case <-ctx.Done():
		return fmt.Errorf("einsy: waiting for %q: %w", ins.message, ctx.Err())
	}
}

func (q *queue) isEmpty() bool {
	return len(q.normal) == 0 && len(q.priority) == 0 && len(q.recovery) == 0 &&
		q.rxYeet == nil && q.m110Slot == nil
}

func (q *queue) trySend() error {
	if q.blocked || q.current != nil || q.isEmpty() {
		return nil
	}

	return q.send()
}

func (q *queue) peekNext() *instruction {
	switch {
	case q.m110Slot != nil:
		return q.m110Slot
	case q.rxYeet != nil:
		return q.rxYeet
	case len(q.recovery) > 0:
		return q.recovery[0]
	case len(q.priority) > 0:
		if q.planner.fed && len(q.normal) > 0 {
			return q.normal[0]
		}

		return q.priority[0]
	default:
		return q.normal[0]
	}
}

func (q *queue) takeNext() {
	switch {
	case q.m110Slot != nil:
		q.current, q.m110Slot = q.m110Slot, nil
	case q.rxYeet != nil:
		q.current, q.rxYeet = q.rxYeet, nil
	case len(q.recovery) > 0:
		q.current, q.recovery = q.recovery[0], q.recovery[1:]
	case len(q.priority) > 0:
		if q.planner.fed && len(q.normal) > 0 {
			// One line of the normal queue, then the planner has to show
			// it is fed again.
			q.planner.fed = false
			q.current, q.normal = q.normal[0], q.normal[1:]
		} else {
			q.current, q.priority = q.priority[0], q.priority[1:]
		}
	case len(q.normal) > 0:
		q.current, q.normal = q.normal[0], q.normal[1:]
	}
}

func (q *queue) send() error {
	// An M110 goes out behind an M400, so the printer has run what it holds
	// before the numbers start again. PrusaLink's comment says G4; it sends
	// M400.
	if _, ok := matchLine(reM110, q.peekNext().message); ok && !q.workedAroundM110 {
		q.m110Slot = mustInstruction("M400")
		q.workedAroundM110 = true
	}

	q.takeNext()
	ins := q.current

	if ins.data == nil {
		if ins.checksum {
			q.remember(ins)
			q.number++

			if q.number == maxLineNumber {
				q.priority = append(q.priority, mustInstruction("M110 N0"))
			}
		}

		ins.fillData(q.number)
	}

	m110, isM110 := matchLine(reM110, ins.message)
	if isM110 {
		q.workedAroundM110 = false
		q.history = q.history[:0]

		if n := m110.group("cmd_number"); n != "" {
			v, err := strconv.Atoi(n)
			if err != nil {
				v = 0
			}

			q.number = v
		}
	}

	if len(ins.data) > rxSize {
		q.log.Warn("einsy: a line is longer than the printer's input buffer",
			"line", string(ins.data), "bytes", len(ins.data), "buffer", rxSize)
	}

	q.hookCapture(ins)
	ins.sent(q.now())

	if isM110 && q.hooks.numberChanged != nil {
		q.hooks.numberChanged(q.number)
	}

	if _, err := q.w.Write(ins.data); err != nil {
		return fmt.Errorf("einsy: write %q: %w", ins.message, err)
	}

	q.traced(">", strings.TrimSuffix(string(ins.data), "\n"))

	return nil
}

func (q *queue) remember(ins *instruction) {
	if len(q.history) == historyLength {
		q.history = append(q.history[:0], q.history[1:]...)
	}

	q.history = append(q.history, ins)
}

// noCapture is the handle of an instruction whose capture is not hooked up.
const noCapture handle = 0

func (q *queue) hookCapture(ins *instruction) {
	if ins.capture == nil {
		return
	}

	// Newer captures win over older ones and over every fixed pattern; only
	// the ok comes first.
	priority := float64(q.now().UnixNano()) / float64(time.Second)
	ins.captureHandle = q.p.add(ins.capture, priority, func(m match) {
		ins.captured = append(ins.captured, m)
	})
}

func (q *queue) teardownCapture(ins *instruction) {
	if ins.capture == nil || ins.captureHandle == noCapture {
		return
	}

	q.p.remove(ins.capture, ins.captureHandle)
	ins.captureHandle = noCapture
}

func (q *queue) confirmed(force bool) {
	q.renewTimeout(true)

	ins := q.current
	if ins == nil || !ins.isSent {
		q.log.Warn("einsy: an ok nothing was waiting for")

		return
	}

	if !ins.confirm(q.now(), force) {
		q.log.Debug("einsy: an instruction refused its ok", "line", ins.message)

		return
	}

	if q.hooks.confirmed != nil {
		q.hooks.confirmed()
	}

	q.teardownCapture(ins)

	if ins.checksum {
		q.planner.add(ins.timeToConfirm.Seconds())
	}

	q.current = nil
}

func (q *queue) resendRequested(m match) {
	number, err := strconv.Atoi(m.group("cmd_number"))
	if err != nil {
		return
	}

	q.log.Info("einsy: resend requested", "from", number, "current", q.number)

	if q.number < number {
		q.log.Warn("einsy: a resend of a line not sent yet")

		return
	}

	if q.current == nil || !q.current.checksum {
		// The printer threw away an unnumbered line too, so that one goes
		// first.
		if sendErr := q.rxGotYeeted(); sendErr != nil {
			q.log.Warn("einsy: could not send a lost line again", "err", sendErr)
		}
	}

	q.resend(q.number - number + 1)
}

// resend puts the last count numbered lines back to go out again. The bound
// is strict, as in PrusaLink: a request reaching back the whole history is
// refused.
func (q *queue) resend(count int) {
	if count <= 0 || count >= len(q.history) {
		q.log.Error("einsy: a resend the history cannot serve")
		q.worstCase()

		return
	}

	q.recovery = q.recovery[:0]
	for _, old := range q.history[len(q.history)-count:] {
		q.recovery = append(q.recovery, &instruction{
			message:  old.message,
			checksum: true,
			data:     old.data,
			number:   old.number,
			done:     make(chan struct{}),
		})
	}
}

// rxGotYeeted sends the instruction in flight again, because the printer
// threw its input buffer away.
func (q *queue) rxGotYeeted() error {
	ins := q.current
	if ins == nil {
		return nil
	}

	q.rxYeet = ins
	q.teardownCapture(ins)
	ins.reset()
	q.current = nil

	return q.send()
}

func (q *queue) worstCase() {
	q.failed = true
	q.log.Error("einsy: serial communication failed")

	if q.hooks.failed != nil {
		q.hooks.failed()
	}
}

func (q *queue) renewTimeout(unstuck bool) {
	q.lastEvent = q.now()
	if unstuck {
		q.stuck = 0
	}
}

func (q *queue) checkStall() error {
	if q.isEmpty() && q.current == nil {
		return nil
	}

	if q.now().Sub(q.lastEvent) <= stallTimeout {
		return nil
	}

	q.log.Info("einsy: no ok in time, the printer probably lost the line",
		"after", stallTimeout)

	q.stuck++
	if q.stuck >= stallsToGiveUp {
		return errStuck
	}

	err := q.rxGotYeeted()
	q.renewTimeout(false)

	return err
}

// flushPrintQueue drops the numbered lines of a print, which only the file
// printer waits on, and it is stopping.
func (q *queue) flushPrintQueue() {
	kept := q.priority[:0]

	for _, ins := range q.priority {
		if !ins.checksum {
			kept = append(kept, ins)
		}
	}

	q.priority = kept
	q.recovery = q.recovery[:0]
	q.throwOutCurrent()
}

// flushQueues confirms everything by force, so nothing waits on a printer
// that has just restarted.
func (q *queue) flushQueues() {
	if q.current != nil {
		q.throwOutCurrent()
		q.takeNext()
	}

	for q.current != nil {
		q.current.sent(q.now())
		q.current.confirm(q.now(), true)
		q.current = nil
		q.takeNext()
	}
}

func (q *queue) throwOutCurrent() {
	if q.current == nil {
		return
	}

	q.current.confirm(q.now(), true)
	q.teardownCapture(q.current)
	q.current = nil
}

// replenishHistory refills the resend history with the gcodes before a power
// panic recovery picks up. The line number is already the one the next line
// takes, so the last of these carries it, as in PrusaLink.
func (q *queue) replenishHistory(gcodes []string) {
	from := q.number - (len(gcodes) - 1)
	q.history = q.history[:0]

	for i, g := range gcodes {
		ins := mustInstruction(g)
		ins.checksum = true
		ins.fillData(from + i)
		q.remember(ins)
	}
}

// printerReconnected clears the queue after the printer restarted. If the
// queue had failed, the printer beeps, stops and says why; if it was printing
// for any reason but a power panic, it stops.
func (q *queue) printerReconnected(wasPrinting, wasPowerPanic bool) {
	q.flushQueues()
	q.blocked = false

	switch {
	case q.failed:
		q.priority = append(q.priority,
			mustInstruction("M300 S880 P200"),
			mustInstruction("M603"),
			mustInstruction("M1 FW COMM ERR. Aborted"))
		q.failed = false
	case wasPrinting && !wasPowerPanic:
		q.priority = append(q.priority, mustInstruction("M603"))
	}
}
