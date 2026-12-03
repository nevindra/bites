package bites

import (
	"context"
)

// RaceEnabled lets the external tests skip an allocation count the race detector changes.
const RaceEnabled = raceEnabled

// StartForTest runs Check, panicking with its RegistrationErrors, then freezes the app and builds
// what start-up builds (the API document), without serving.
func StartForTest(a *App) {
	a.mustCheck()
	a.start()
}

// CloseForTest closes the app at once, as the end of a process does: every connection is closed
// and the Components are stopped with a context already done.
func CloseForTest(a *App) error { return a.close() }

// ShutdownForTest drains the app within ctx, as the end of the context given to Serve does.
func ShutdownForTest(a *App, ctx context.Context) error { return a.shutdown(ctx) }

// ClockForTest is the clock the app measures its deadlines on.
func ClockForTest(a *App) Clock { return a.clk }
