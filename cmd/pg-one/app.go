package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/httpapi"
	"github.com/hstarorg/pg-one/web"
)

func run(ctx context.Context, cfg config) error {
	db, err := data.OpenSQLite(ctx, cfg.databasePath)
	if err != nil {
		return err
	}
	defer db.Close()

	auth := biz.NewAuth(data.NewAuthStore(db), cfg.setupToken)
	api := httpapi.New(auth, db.PingContext, web.Assets(), cfg.publicOrigin)
	server := &http.Server{
		Handler: api, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	listener, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		return err
	}
	slog.Info("pg-one listening", "address", listener.Addr().String())
	if cfg.setupToken == "" {
		slog.Info("initial setup is disabled unless PGONE_SETUP_TOKEN is configured")
	}
	exited := make(chan error, 1)
	go func() {
		exited <- server.Serve(listener)
	}()

	select {
	case err := <-exited:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return err
		}
		err := <-exited
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
