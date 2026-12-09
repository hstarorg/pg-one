package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := readConfig()
	if err == nil {
		err = run(ctx, cfg)
	}
	if err != nil {
		slog.Error("pg-one stopped", "error", err)
		os.Exit(1)
	}
}
