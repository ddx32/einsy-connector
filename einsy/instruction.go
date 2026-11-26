package einsy

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// instruction is one line for the printer, PrusaLink's Instruction,
// MatchableInstruction and MandatoryMatchableInstruction in one type: capture
// nil is the first, capture set is the second, and mandatory adds the third.
//
// The queue's goroutine owns every field but done, which closes once the
// printer confirmed the line or the queue gave up on it.
type instruction struct {
	message string

	// checksum numbers the line and adds the XOR, which only printing does.
	checksum bool

	// capture collects every line it matches between the send and the ok.
	capture *regexp.Regexp

	// mandatory refuses the ok until capture matched something.
	mandatory bool

	captured      []match
	captureHandle handle

	data   []byte // the bytes sent, kept for a resend
	number int    // the line number, when checksum is set

	sentAt        time.Time
	isSent        bool
	timeToConfirm time.Duration

	done      chan struct{}
	confirmed bool
}

func newInstruction(message string) (*instruction, error) {
	if strings.Contains(message, "\n") {
		return nil, fmt.Errorf("an instruction cannot contain a newline: %q", message)
	}

	return &instruction{message: message, done: make(chan struct{})}, nil
}

// mustInstruction is for the queue's own fixed lines, which never carry a
// newline.
func mustInstruction(message string) *instruction {
	i, err := newInstruction(message)
	if err != nil {
		panic(err)
	}

	return i
}

// fillData builds the bytes to send: `N<n> <message> *<xor>` when numbered,
// the bare message otherwise, and a newline. The XOR covers everything before
// the `*`, the space in front of it included.
func (i *instruction) fillData(number int) {
	if !i.checksum {
		i.data = []byte(i.message + "\n")

		return
	}

	body := "N" + strconv.Itoa(number) + " " + i.message + " "
	i.data = []byte(body + "*" + strconv.Itoa(int(checksum(body))) + "\n")
	i.number = number
}

func checksum(s string) byte {
	var sum byte
	for j := range len(s) {
		sum ^= s[j]
	}

	return sum
}

func (i *instruction) sent(now time.Time) {
	i.isSent = true
	i.sentAt = now
}

// reset forgets the send, so the instruction goes out again.
func (i *instruction) reset() {
	i.isSent = false
	i.sentAt = time.Time{}
}

// confirm takes the printer's ok. A mandatory instruction that captured
// nothing refuses it unless forced, which leaves it in flight until a stall
// sends it again.
func (i *instruction) confirm(now time.Time, force bool) bool {
	if i.mandatory && len(i.captured) == 0 && !force {
		return false
	}

	i.timeToConfirm = now.Sub(i.sentAt)
	if !i.confirmed {
		i.confirmed = true
		close(i.done)
	}

	return true
}
