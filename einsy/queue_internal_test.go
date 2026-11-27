package einsy

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNumberedLinesCarryPrusaLinksChecksum(t *testing.T) {
	// The expected bytes are what PrusaLink's Instruction.fill_data writes.
	for _, c := range []struct {
		n    int
		msg  string
		want string
	}{
		{1, "G28", "N1 G28 *50\n"},
		{42, "G1 X10 Y20 E0.5", "N42 G1 X10 Y20 E0.5 *114\n"},
		{0, "M110 N0", "N0 M110 N0 *93\n"},
	} {
		i := mustInstruction(c.msg)
		i.checksum = true
		i.fillData(c.n)

		if string(i.data) != c.want {
			t.Errorf("fillData(%d, %q) = %q, want %q", c.n, c.msg, i.data, c.want)
		}
	}

	plain := mustInstruction("M105")
	plain.fillData(7)

	if string(plain.data) != "M105\n" {
		t.Errorf("an unnumbered line = %q, want %q", plain.data, "M105\n")
	}
}

func TestAnInstructionRefusesANewline(t *testing.T) {
	if _, err := newInstruction("G28\nG29"); err == nil {
		t.Fatal("an instruction with a newline was taken")
	}
}

func TestAPrintGoesOutNumberedAfterAnM400AndM110(t *testing.T) {
	l := newLink(t, queueHooks{})
	l.start(t)

	reset := mustInstruction("M110 N0")
	l.send(t, true, reset)
	l.send(t, true, numbered(t, "G28", "G1 X10", "G1 Y10")...)

	want := []string{"M400", "M110 N0", "N1 G28 *50", "N2 G1 X10 *115", "N3 G1 Y10 *115"}
	if got := l.sim.received(); !slices.Equal(got, want) {
		t.Fatalf("the printer received\n%q\nwant\n%q", got, want)
	}
}

func TestAGarbledLineIsSentAgainFromHistory(t *testing.T) {
	l := newLink(t, queueHooks{})
	l.sim.corrupt[3] = true
	l.start(t)

	l.send(t, true, mustInstruction("M110 N0"))
	lines := numbered(t, "G1 X1", "G1 X2", "G1 X3", "G1 X4")
	l.send(t, true, lines...)

	want := []string{"M400", "M110 N0", "G1 X1", "G1 X2", "G1 X3", "G1 X4"}
	if got := l.sim.ran(); !slices.Equal(got, want) {
		t.Fatalf("the printer ran %q, want %q", got, want)
	}

	sent := l.sim.received()
	if n := strings.Count(strings.Join(sent, "\n"), "N3 G1 X3"); n != 2 {
		t.Fatalf("line 3 went out %d times, want twice: %q", n, sent)
	}
}

func TestAResendTheHistoryCannotServeFailsTheQueue(t *testing.T) {
	failed := make(chan struct{}, 1)

	l := newLink(t, queueHooks{failed: func() { failed <- struct{}{} }})
	l.sim.corrupt[1] = true // the first line after M110: history holds one line
	l.start(t)

	l.send(t, true, mustInstruction("M110 N0"))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := l.q.enqueue(ctx, true, numbered(t, "G28")...); err != nil {
		t.Fatal(err)
	}

	select {
	case <-failed:
	case <-ctx.Done():
		t.Fatal("PrusaLink's strict bound refuses this resend; the queue did not fail")
	}
}

func TestAMandatoryInstructionTakesItsAnswer(t *testing.T) {
	l := newLink(t, queueHooks{})
	l.start(t)

	ins := mustInstruction("M862.2 Q")
	ins.capture = rePrinterType
	ins.mandatory = true
	l.send(t, false, ins)

	if len(ins.captured) != 1 || ins.captured[0].group("code") != "302" {
		t.Fatalf("captured %v, want the type code 302", ins.captured)
	}
}

func TestTheCaptureOutranksTheFixedPatterns(t *testing.T) {
	p := &parser{}

	var fixed, captured int

	p.add(rePrinterType, 0, func(match) { fixed++ })
	h := p.add(rePrinterType, 5, func(match) { captured++ })

	p.decide("302")

	if fixed != 1 || captured != 1 {
		t.Fatalf("one pattern, two handlers: fixed %d, captured %d, want 1 and 1", fixed, captured)
	}

	p.remove(rePrinterType, h)
	p.decide("302")

	if fixed != 2 || captured != 1 {
		t.Fatalf("after remove: fixed %d, captured %d, want 2 and 1", fixed, captured)
	}
}

func TestTheFirstMatchingPatternTakesTheLine(t *testing.T) {
	p := &parser{}

	var order []string

	p.add(reAttention, 0, func(match) { order = append(order, "older") })
	p.add(reBusy, 0, func(match) { order = append(order, "busy") })
	p.add(regexp.MustCompile(`.*`), 0, func(match) { order = append(order, "any") })
	p.add(reConfirmation, 1e18, func(match) { order = append(order, "ok") })

	for _, line := range []string{"echo:busy: paused for user", "echo:busy: processing", "ok", "other"} {
		p.decide(line)
	}

	want := []string{"older", "busy", "ok", "any"}
	if !slices.Equal(order, want) {
		t.Fatalf("handlers ran %q, want %q", order, want)
	}
}

func TestThreeStallsInARowEndTheQueue(t *testing.T) {
	l := newLink(t, queueHooks{})
	l.sim.silentOn["G4 S1"] = true

	var clock atomic.Int64
	clock.Store(1000)
	l.q.now = func() time.Time { return time.Unix(clock.Load(), 0) }

	ctx := t.Context()

	errc := make(chan error, 1)
	go func() { errc <- l.q.run(ctx, l.lines) }()

	ins := mustInstruction("G4 S1")
	if err := l.q.enqueue(ctx, false, ins); err != nil {
		t.Fatal(err)
	}

	for range stallsToGiveUp {
		clock.Add(int64((stallTimeout + time.Second) / time.Second))

		var err error
		if doErr := l.q.do(ctx, func() { err = l.q.checkStall() }); doErr != nil {
			t.Fatal(doErr)
		}

		if err != nil {
			if !errors.Is(err, errStuck) {
				t.Fatalf("stall: %v", err)
			}

			// The last resend crosses the pipe after checkStall returns.
			var got int
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if got = strings.Count(strings.Join(l.sim.received(), "\n"), "G4 S1"); got >= stallsToGiveUp {
					break
				}
			}

			if got != stallsToGiveUp {
				t.Fatalf("the silent line went out %d times, want %d", got, stallsToGiveUp)
			}

			return
		}
	}

	t.Fatal("the queue kept going after three stalls")
}

func TestThePlannerSplitsAtThe95thPercentile(t *testing.T) {
	p := newPlanner("")

	for i := range plannerWindow {
		p.add(float64(i%100) / 1000) // 0 to 99 ms, evenly
	}

	if got := p.threshold(); got < 0.093 || got > 0.096 {
		t.Fatalf("threshold %.4f s, want about 0.095 s", got)
	}

	p.add(0.2)

	if !p.fed {
		t.Fatal("a line slower than the threshold did not count as fed")
	}

	if err := p.save(); err != nil {
		t.Fatal(err)
	}
}

func TestLinesAreReadAsCodePage437(t *testing.T) {
	if got := decode437([]byte("T:21.0 \xf8C\x00")); got != "T:21.0 °C\x00" {
		t.Fatalf("decode437 = %q", got)
	}
}

func TestAProbeNamesThePrinter(t *testing.T) {
	l := newLink(t, queueHooks{})

	got, err := probe(context.Background(), l.q.w, l.lines)
	if err != nil {
		t.Fatal(err)
	}

	if got.model != "MK3S" || got.firmware != "3.14.1-8237" {
		t.Fatalf("probe = %+v", got)
	}
}
