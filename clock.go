package bites

import "time"

// Clock reads the time and schedules a function; the app takes one with Options.Clock so a timeout, a
// heartbeat or an idle limit is tested by moving time forward instead of waiting for it
// (ADR 0027). The machine's clock is the default, and bitetest.NewClock is the one a test moves.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// AfterFunc runs f once d has passed, on a goroutine of the clock's choosing; Stop on the
	// Timer it returns cancels a call that has not run.
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a pending Clock.AfterFunc: Stop prevents the function from running and reports whether
// it stopped a call that had not run. *time.Timer is one. It is the interface literal itself, so a
// Clock written by an application names it as Timer or as interface{ Stop() bool }.
type Timer = interface{ Stop() bool }
