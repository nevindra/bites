package bites

import (
	"time"
)

// RaceEnabled lets the external tests skip an allocation count the race detector changes.
const RaceEnabled = raceEnabled

// StartForTest freezes the app and builds what start-up builds (the API document), without serving.
func StartForTest(a *App) { a.start() }

// SetRunServeWait sets how long Run waits for a serve function after the app stopped, and returns
// what puts it back.
func SetRunServeWait(d time.Duration) (restore func()) {
	old := runServeWait
	runServeWait = d
	return func() { runServeWait = old }
}
