// Command orders is the orders service of the shop: it prices an order with the catalog service,
// tells sockets and an event stream when an order's status changes, and keeps an invoice per
// order. Its orders live in memory.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites/modules/config"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := config.Load[Settings](config.Process())
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(s.InvoiceDir, 0o750); err != nil {
		log.Fatal(err)
	}
	if err := newApp(s).ListenAndServe(ctx, s.Listen); err != nil {
		log.Fatal(err)
	}
}
