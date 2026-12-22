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
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/httpapi"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
	"github.com/hstarorg/pg-one/web"
)

func run(ctx context.Context, cfg config) error {
	db, err := data.OpenSQLite(ctx, cfg.databasePath)
	if err != nil {
		return err
	}
	defer db.Close()

	box, err := secretbox.New(cfg.secretKey)
	if err != nil {
		return err
	}

	pgPools := postgres.NewPoolManager()
	defer pgPools.Close()

	authStore := data.NewAuthStore(db)
	auth := biz.NewAuth(authStore)
	serverStore := data.NewServerStore(db)
	dbRefStore := data.NewDatabaseRefStore(db)
	historyStore := data.NewQueryHistoryStore(db)
	maintenance := biz.NewMaintenance(authStore, historyStore, cfg.queryHistoryRetentionDays)
	maintenance.Start(ctx)
	auditStore := data.NewAuditStore(db)
	auth.SetAuditStore(auditStore)
	ticketStore := data.NewTicketStore(db)
	pgCatalog := postgres.NewCatalog()
	pgCatalog.SetPoolManager(pgPools)
	queryRunner := postgres.NewQueryRunner()
	queryRunner.SetPoolManager(pgPools)
	rolesMgr := postgres.NewRolesManager()
	rolesMgr.SetPoolManager(pgPools)
	servers := biz.NewServers(serverStore, auditStore, postgres.NewProber(), box)
	servers.SetActiveJobCounter(ticketStore)
	servers.SetPoolEvictor(pgPools)
	catalog := biz.NewCatalog(serverStore, dbRefStore, historyStore, auditStore, pgCatalog, box)
	queries := biz.NewQueries(serverStore, dbRefStore, historyStore, data.NewSavedQueryStore(db), queryRunner, box)
	roles := biz.NewRoles(serverStore, auditStore, pgCatalog, rolesMgr, box)
	tickets := biz.NewTickets(serverStore, dbRefStore, ticketStore, auditStore, pgCatalog, postgres.NewTicketExecutor(), box)
	catalog.SetTicketRunner(tickets)
	roles.SetTicketRunner(tickets)
	tickets.StartWorker(ctx)
	backupStore := data.NewBackupStore(db)
	backups := biz.NewBackups(backupStore, serverStore, cfg.publicOrigin)
	if err := backups.StartScheduler(ctx); err != nil {
		return err
	}
	api := httpapi.New(auth, servers, catalog, queries, roles, tickets, backups, db.PingContext, web.Assets(), cfg.publicOrigin)
	server := &http.Server{
		Handler:           api,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	listener, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		return err
	}
	slog.Info("pg-one listening", "address", listener.Addr().String())
	if cfg.publicOrigin == "" {
		if host, _, hErr := net.SplitHostPort(cfg.addr); hErr == nil && (host == "" || host == "0.0.0.0" || host == "::") {
			slog.Warn("listening on non-loopback address without PGONE_PUBLIC_ORIGIN; set PGONE_PUBLIC_ORIGIN=https://... when deploying behind a reverse proxy")
		}
	}
	exited := make(chan error, 1)
	go func() {
		exited <- server.Serve(listener)
	}()

	select {
	case err := <-exited:
		backups.Shutdown()
		tickets.Wait()
		backups.Wait()
		maintenance.Wait()
		return err
	case <-ctx.Done():
		// Wake any parked agent long-poll requests before draining active HTTP connections.
		backups.Shutdown()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		shutdownErr := server.Shutdown(shutdownCtx)
		if shutdownErr != nil {
			_ = server.Close()
		}

		workersDone := make(chan struct{})
		go func() {
			tickets.Wait()
			backups.Wait()
			maintenance.Wait()
			close(workersDone)
		}()
		select {
		case <-workersDone:
		case <-shutdownCtx.Done():
		}

		if shutdownErr != nil {
			return shutdownErr
		}
		err := <-exited
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
