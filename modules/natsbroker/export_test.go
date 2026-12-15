package natsbroker

// SetBeforeSweep makes Close call f once it no longer waits for Run, before it ends what is left.
func SetBeforeSweep(b *Broker, f func()) { b.beforeSweep = f }

// SetBeforeReport makes the client's error handler call f before it records a refusal.
func SetBeforeReport(b *Broker, f func()) { b.beforeReport = f }
