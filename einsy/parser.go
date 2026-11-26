package einsy

import (
	"regexp"
	"sync"
)

// parser sends each printer line to the handlers of the first pattern that
// matches it, PrusaLink's SerialParser. Patterns are tried by priority, the
// highest first; among equal priorities the one added first wins, which is
// what PrusaLink's SortedKeyList does. All handlers of the winning pattern
// run, and no other pattern sees the line.
type parser struct {
	mu    sync.Mutex
	rules []*rule
	next  handle
}

type rule struct {
	re       *regexp.Regexp
	priority float64
	handlers map[handle]func(match)
	order    []handle
}

// handle names one handler, so it can be removed again: Go cannot compare
// funcs as blinker compares receivers.
type handle int

// add registers fn for re. A pattern that already has handlers keeps one rule;
// a higher priority moves it up, a lower one leaves it where it is.
func (p *parser) add(re *regexp.Regexp, priority float64, fn func(match)) handle {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.next++
	h := p.next

	r := p.find(re)
	if r == nil {
		r = &rule{re: re, priority: priority, handlers: map[handle]func(match){}}
		p.insert(r)
	} else if priority > r.priority {
		p.drop(r)
		r.priority = priority
		p.insert(r)
	}

	r.handlers[h] = fn
	r.order = append(r.order, h)

	return h
}

// remove drops one handler, and the pattern with its last one.
func (p *parser) remove(re *regexp.Regexp, h handle) {
	p.mu.Lock()
	defer p.mu.Unlock()

	r := p.find(re)
	if r == nil {
		return
	}

	delete(r.handlers, h)

	for i, o := range r.order {
		if o == h {
			r.order = append(r.order[:i], r.order[i+1:]...)

			break
		}
	}

	if len(r.handlers) == 0 {
		p.drop(r)
	}
}

// decide runs the handlers of the first pattern that matches line. The
// handlers run without the lock, so they may add and remove handlers
// themselves.
func (p *parser) decide(line string) {
	p.mu.Lock()

	var (
		fns []func(match)
		m   match
	)

	for _, r := range p.rules {
		if got, ok := matchLine(r.re, line); ok {
			m = got
			for _, h := range r.order {
				fns = append(fns, r.handlers[h])
			}

			break
		}
	}
	p.mu.Unlock()

	for _, fn := range fns {
		fn(m)
	}
}

func (p *parser) find(re *regexp.Regexp) *rule {
	for _, r := range p.rules {
		if r.re == re {
			return r
		}
	}

	return nil
}

// insert puts r after every rule of the same or a higher priority.
func (p *parser) insert(r *rule) {
	at := len(p.rules)

	for i, o := range p.rules {
		if o.priority < r.priority {
			at = i

			break
		}
	}

	p.rules = append(p.rules, nil)
	copy(p.rules[at+1:], p.rules[at:])
	p.rules[at] = r
}

func (p *parser) drop(r *rule) {
	for i, o := range p.rules {
		if o == r {
			p.rules = append(p.rules[:i], p.rules[i+1:]...)

			return
		}
	}
}
