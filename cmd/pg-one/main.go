package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) > 1 && os.Args[1] == "agent" {
		if err := runAgentCommand(ctx, os.Args[2:]); err != nil {
			slog.Error("pg-one agent stopped", "error", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := readConfig()
	if err == nil {
		err = run(ctx, cfg)
	}
	if err != nil {
		slog.Error("pg-one stopped", "error", err)
		os.Exit(1)
	}
}
