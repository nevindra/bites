//go:build ignore

package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"bites.dev/bites"
	"bites.dev/bites/config"
	"bites.dev/bites/storage"
)

type Settings struct {
	StorageDir string        `env:"STORAGE_DIR"`
	Token      config.Secret `env:"UPLOAD_TOKEN"`
	SignKey    config.Key    `env:"SIGN_KEY"` // 64 hex characters
	Listen     string        `env:"LISTEN" default:":8080"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var s Settings
	if err := config.Load(&s); err != nil {
		log.Fatal(err)
	}
	store, err := storage.Local(s.StorageDir) // creates the directory, refuses a file
	if err != nil {
		log.Fatal(err)
	}
	if err := newApp(store, s.Token, s.SignKey, bites.WithAddr(s.Listen)).Run(ctx); err != nil {
		log.Fatal(err)
	}
}
