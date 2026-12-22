package natsbroker

import "context"

// SetBeforeSweep makes Close call f once it no longer waits for Run, before it ends what is left.
func SetBeforeSweep(b *Broker, f func()) { b.beforeSweep = f }

// SetBeforeReport makes the client's error handler call f before it records a refusal.
func SetBeforeReport(b *Broker, f func()) { b.beforeReport = f }

// Dropped is how many messages NATS has dropped because the deliveries ran behind.
func Dropped(b *Broker) int {
	n, _ := b.ns.Load().Dropped()
	return n
}

// AwaitReport is what a flush round does once its PONG came and the client's last error is a
// refusal.
func AwaitReport(ctx context.Context, b *Broker) error {
	b.mu.RLock()
	nc := b.conn
	b.mu.RUnlock()
	return b.awaitReport(ctx, nc)
}
