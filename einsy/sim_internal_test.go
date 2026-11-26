package einsy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// simPrinter answers as Prusa firmware 3.14 does on its serial line: numbered
// lines must count up by one and carry the right XOR, else it asks for a
// resend; every line gets an ok.
type simPrinter struct {
	mu       sync.Mutex
	last     int                      // the last numbered line taken
	got      []string                 // every line received, as sent
	taken    []string                 // the gcode of every line run, in order
	corrupt  map[int]bool             // numbered lines to refuse once, as if garbled
	answers  map[string][]string      // said before the ok
	after    map[string][]string      // said after it
	silentOn map[string]bool          // lines answered with nothing at all
	moveTime time.Duration            // how long a numbered line takes to run
	holds    map[string]time.Duration // how long a gcode keeps the printer before its ok
	dropping bool                     // after M603, numbered lines get no ok
	dropAll  bool                     // set to make M603 start dropping
	out      io.Writer
}

func newSimPrinter(out io.Writer) *simPrinter {
	return &simPrinter{
		out:     out,
		corrupt: map[int]bool{},
		answers: map[string][]string{
			"PRUSA Fir": {"3.14.1-8237"},
			"M862.2 Q":  {"302"},
			"PRUSA SN":  {"CZPX0000X000X000000"},
			"M862.1 Q":  {"0.40"},
			"M220":      {"100%"},
			"M221":      {"100%"},
			// No card, as the recorded MK3S had none.
			"M20 LT": {"Begin file list", "End file list"},
			"M21":    {"Sending 0xFF", "echo:SD init fail"},
		},
		after: map[string][]string{
			"M601": {"//action:paused"},
			"M602": {"//action:resumed"},
			"M603": {"//action:cancel"},
		},
		silentOn: map[string]bool{},
	}
}

func (s *simPrinter) serve(in io.Reader) {
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		s.handle(sc.Text())
	}
}

func (s *simPrinter) say(lines ...string) {
	for _, l := range lines {
		_, _ = io.WriteString(s.out, l+"\n")
	}
}

func (s *simPrinter) handle(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.got = append(s.got, line)

	gcode := line
	if strings.HasPrefix(line, "N") {
		n, body, ok := s.checkNumbered(line)
		if !ok {
			return
		}

		s.last, gcode = n, body
		time.Sleep(s.moveTime)

		if s.dropping {
			s.got = append(s.got, "dropped "+body)

			return
		}
	}

	if s.silentOn[gcode] {
		return
	}

	if gcode == "M603" && s.dropAll {
		s.dropping = true
	}

	if num, ok := strings.CutPrefix(gcode, "M110 N"); ok {
		s.last, _ = strconv.Atoi(num)
	}

	s.taken = append(s.taken, gcode)
	time.Sleep(s.holds[gcode])
	s.say(s.answers[gcode]...)
	s.say("ok")
	s.say(s.after[gcode]...)
}

// checkNumbered takes `N<n> <gcode> *<xor>` apart, and asks for a resend when
// the number or the XOR is wrong.
func (s *simPrinter) checkNumbered(line string) (int, string, bool) {
	star := strings.LastIndexByte(line, '*')
	sp := strings.IndexByte(line, ' ')
	n, _ := strconv.Atoi(line[1:sp])
	sum, _ := strconv.Atoi(line[star+1:])
	body := strings.TrimSuffix(line[sp+1:star], " ")

	switch {
	case int(checksum(line[:star])) != sum || s.corrupt[n]:
		delete(s.corrupt, n)
		s.say(fmt.Sprintf("Error:checksum mismatch, Last Line: %d", s.last),
			fmt.Sprintf("Resend: %d", s.last+1), "ok")

		return 0, "", false
	case n != s.last+1 && !strings.HasPrefix(body, "M110"):
		s.say(fmt.Sprintf("Error:Line Number is not Last Line Number+1, Last Line: %d", s.last),
			fmt.Sprintf("Resend: %d", s.last+1), "ok")

		return 0, "", false
	}

	return n, body, true
}

func (s *simPrinter) ran() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.taken...)
}

func (s *simPrinter) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.got...)
}

// link is a queue wired to a simulated printer.
type link struct {
	q     *queue
	p     *parser
	sim   *simPrinter
	lines chan string
	errc  chan error
}

func newLink(t *testing.T, hooks queueHooks) *link {
	t.Helper()

	hostR, simW := io.Pipe()
	simR, hostW := io.Pipe()

	sim := newSimPrinter(simW)
	go sim.serve(simR)

	ctx, cancel := context.WithCancel(context.Background())
	lines := make(chan string)
	p := &parser{}
	q := newQueue(hostW, p, slog.New(slog.DiscardHandler), "", hooks)

	l := &link{q: q, p: p, sim: sim, lines: lines, errc: make(chan error, 1)}

	go func() { _ = readLines(ctx, hostR, lines) }()

	t.Cleanup(func() {
		cancel()
		_ = hostW.Close()
		_ = simW.Close()
	})

	return l
}

func (l *link) start(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() { l.errc <- l.q.run(ctx, l.lines) }()
}

func (l *link) send(t *testing.T, front bool, ins ...*instruction) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := l.q.enqueue(ctx, front, ins...); err != nil {
		t.Fatal(err)
	}

	for _, i := range ins {
		if err := l.q.wait(ctx, i); err != nil {
			t.Fatal(err)
		}
	}
}

func numbered(t *testing.T, msgs ...string) []*instruction {
	t.Helper()

	out := make([]*instruction, 0, len(msgs))
	for _, m := range msgs {
		i := mustInstruction(m)
		i.checksum = true
		out = append(out, i)
	}

	return out
}
