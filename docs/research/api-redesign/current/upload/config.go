package main

import (
	"encoding/hex"
	"errors"
	"os"
)

// Config is what the process is told by its environment.
type Config struct {
	StorageDir string // STORAGE_DIR: where the files live
	Token      string // TOKEN: the bearer token every API caller sends
	SignKey    []byte // SIGN_KEY: 64 hex characters, the 32 bytes that sign download links
	Listen     string // LISTEN: the address to serve, ":8080" when unset
}

func loadConfig() (Config, error) {
	cfg := Config{
		StorageDir: os.Getenv("STORAGE_DIR"),
		Token:      os.Getenv("TOKEN"),
		Listen:     os.Getenv("LISTEN"),
	}
	if cfg.Listen == "" {
		cfg.Listen = ":8080"
	}
	if cfg.StorageDir == "" || cfg.Token == "" {
		return cfg, errors.New("STORAGE_DIR and TOKEN must be set")
	}
	key, err := hex.DecodeString(os.Getenv("SIGN_KEY"))
	if err != nil {
		return cfg, errors.New("SIGN_KEY must be 64 hex characters")
	}
	cfg.SignKey = key
	return cfg, nil
}
