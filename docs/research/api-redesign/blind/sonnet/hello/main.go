//go:build ignore

package main

import (
	"cmp"
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"bites.dev/bites"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := newApp(bites.WithAddr(cmp.Or(os.Getenv("LISTEN"), ":8080")))
	// Run builds the app (every Registration check), serves, and on ctx
	// cancellation drains in-flight requests before it returns.
	if err := app.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
