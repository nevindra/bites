// Command catalog is the products service of the shop: a public read API and a write API behind a
// token that holds the write scope. Its products live in memory.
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
	if err := newApp(s, NewMemStore()).ListenAndServe(ctx, s.Listen); err != nil {
		log.Fatal(err)
	}
}
