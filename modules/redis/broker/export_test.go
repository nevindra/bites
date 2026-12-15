package broker

// SetBeforeSweep makes Close call f once it no longer waits for Run, before it ends what is left.
func SetBeforeSweep(b *Broker, f func()) { b.beforeSweep = f }
