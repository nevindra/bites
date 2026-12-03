//go:build ignore

// Command upload stores images on a disk and serves them back, with signed links.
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
	if err := newApp(s).ListenAndServe(ctx, s.Listen); err != nil {
		log.Fatal(err)
	}
}
