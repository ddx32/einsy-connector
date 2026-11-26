package einsy

import (
	"container/heap"
	"math"
	"os"
	"strconv"
	"strings"
)

// The constants of PrusaLink's IsPlannerFed.
const (
	plannerWindow           = 10000 // confirm times the percentile is computed from
	plannerRatio            = 0.95  // the percentile
	plannerIgnoreAbove      = 1.0   // seconds; a slower ok is not about the planner
	plannerDefaultThreshold = 0.13  // seconds, until the window is full
)

// planner guesses whether the printer's motion planner is full: when it is,
// the ok for a printed line comes later. It keeps the 95th percentile of the
// last 10000 confirm times as a moving split between two heaps, and calls the
// planner fed when a line took longer than that. While fed, the queue lets one
// line of the normal queue past the priority queue.
//
// PrusaLink's IsPlannerFed, with the threshold kept in a file across restarts.
type planner struct {
	path    string
	initial float64
	fed     bool

	window []*timeValue // oldest first
	short  timeHeap     // the times under the split, the largest on top
	long   timeHeap     // the times over it, the smallest on top
}

type timeValue struct {
	value float64
	long  bool
	index int
}

// timeHeap is a heap that knows each item's place, so the oldest can leave
// from the middle of it.
type timeHeap struct {
	items []*timeValue
	max   bool
}

func (h *timeHeap) Len() int { return len(h.items) }

func (h *timeHeap) Less(i, j int) bool {
	if h.max {
		return h.items[i].value > h.items[j].value
	}

	return h.items[i].value < h.items[j].value
}

func (h *timeHeap) Swap(i, j int) {
	h.items[i], h.items[j] = h.items[j], h.items[i]
	h.items[i].index = i
	h.items[j].index = j
}

func (h *timeHeap) Push(x any) {
	t, _ := x.(*timeValue)
	t.index = len(h.items)
	h.items = append(h.items, t)
}

func (h *timeHeap) Pop() any {
	n := len(h.items) - 1
	t := h.items[n]
	h.items = h.items[:n]

	return t
}

func (h *timeHeap) top() float64 { return h.items[0].value }

// newPlanner reads the threshold an earlier run saved at path. An empty path,
// a missing file or a bad one leave the default.
func newPlanner(path string) *planner {
	p := &planner{path: path, initial: plannerDefaultThreshold, short: timeHeap{max: true}}

	if path == "" {
		return p
	}

	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		return p
	}

	if v, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64); err == nil {
		p.initial = v
	}

	return p
}

func (p *planner) threshold() float64 {
	if len(p.window) < plannerWindow {
		return p.initial
	}

	return p.dynamic()
}

func (p *planner) dynamic() float64 {
	switch {
	case p.short.Len() == 0 && p.long.Len() == 0:
		return math.Inf(1)
	case p.long.Len() == 0:
		return p.short.top()
	default:
		return (p.long.top() + p.short.top()) / 2 //nolint:mnd // the mean of the two
	}
}

// add takes the seconds one printed line took from send to ok.
func (p *planner) add(seconds float64) {
	if seconds > plannerIgnoreAbove {
		return
	}

	if len(p.window) >= plannerWindow {
		p.removeOldest()
	}

	p.insert(seconds)
	p.fed = seconds > p.threshold()
}

func (p *planner) removeOldest() {
	t := p.window[0]
	p.window = p.window[1:]

	if t.long {
		heap.Remove(&p.long, t.index)
	} else {
		heap.Remove(&p.short, t.index)
	}

	p.balance()
}

func (p *planner) insert(value float64) {
	t := &timeValue{value: value}

	switch {
	case p.short.Len() == 0:
		p.push(t, false)
	case p.long.Len() == 0:
		if p.short.top() > value {
			larger, _ := heap.Pop(&p.short).(*timeValue)
			p.push(t, false)
			p.push(larger, true)
		} else {
			p.push(t, true)
		}
	default:
		p.push(t, value >= p.dynamic())
		p.balance()
	}

	p.window = append(p.window, t)
}

func (p *planner) push(t *timeValue, long bool) {
	t.long = long
	if long {
		heap.Push(&p.long, t)
	} else {
		heap.Push(&p.short, t)
	}
}

// balance keeps 95 % of the times in the short heap, give or take one.
func (p *planner) balance() {
	numShort := p.short.Len()
	ideal := int(math.RoundToEven(float64(numShort+p.long.Len()) * plannerRatio))

	switch {
	case numShort < ideal-1:
		t, _ := heap.Pop(&p.long).(*timeValue)
		p.push(t, false)
	case numShort > ideal+1:
		t, _ := heap.Pop(&p.short).(*timeValue)
		p.push(t, true)
	}
}

// save keeps the threshold for the next run once the window is full, as
// PrusaLink does when it stops.
func (p *planner) save() error {
	if p.path == "" || len(p.window) < plannerWindow {
		return nil
	}

	return os.WriteFile(p.path, []byte(strconv.FormatFloat(p.dynamic(), 'g', -1, 64)), 0o600)
}
