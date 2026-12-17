package main

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hstarorg/pg-one/internal/infra/pgbackrest"
)

func runAgentCommand(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pg-one agent", flag.ContinueOnError)

	defaultWorkDir := envOrDefault("PGONE_AGENT_WORK_DIR", filepath.Join(os.TempDir(), "pg-one-agent"))
	defaultPort := 0
	if rawPort := strings.TrimSpace(os.Getenv("PGONE_PG_PORT")); rawPort != "" {
		if p, err := strconv.Atoi(rawPort); err == nil {
			defaultPort = p
		}
	}

	serverURL := fs.String("server-url", envOrDefault("PGONE_SERVER_URL", "http://127.0.0.1:5000"), "PGOne Web control-plane base URL")
	token := fs.String("token", os.Getenv("PGONE_AGENT_TOKEN"), "Per-server pg-one agent pull token (pga_...)")
	pgData := fs.String("pg-data", os.Getenv("PGONE_PG_DATA"), "PostgreSQL PGDATA directory path on this host")
	workDir := fs.String("work-dir", defaultWorkDir, "Agent local state directory for controlled pgbackrest.conf and logs")
	pgPort := fs.Int("pg-port", defaultPort, "Optional local PostgreSQL port")
	pgUser := fs.String("pg-user", os.Getenv("PGONE_PG_USER"), "Optional local PostgreSQL role for pgBackRest")
	pgSocket := fs.String("pg-socket", os.Getenv("PGONE_PG_SOCKET"), "Optional local PostgreSQL Unix socket directory")
	pgbackrestBin := fs.String("pgbackrest-bin", envOrDefault("PGONE_PGBACKREST_BIN", "pgbackrest"), "Path to pgbackrest executable")
	controldataBin := fs.String("pg-controldata-bin", envOrDefault("PGONE_PG_CONTROLDATA_BIN", "pg_controldata"), "Path to pg_controldata executable")
	pollWait := fs.Int("poll-wait", 20, "Long-poll wait duration in seconds (1..25)")
	heartbeatSec := fs.Int("heartbeat-sec", 15, "Lease heartbeat interval in seconds")
	once := fs.Bool("once", false, "Run a single claim/execute cycle and exit")
	restoreDrills := fs.Bool("allow-restore-drills", false, "Allow restoring into temporary isolated instances in the agent work directory")

	if err := fs.Parse(args); err != nil {
		return err
	}

	agent, err := pgbackrest.NewAgent(pgbackrest.AgentConfig{
		ServerURL:          *serverURL,
		Token:              *token,
		WorkDir:            *workDir,
		PGDataPath:         *pgData,
		PGPort:             *pgPort,
		PGUser:             *pgUser,
		PGSocket:           *pgSocket,
		BinaryPath:         *pgbackrestBin,
		ControldataBinary:  *controldataBin,
		PollWaitSeconds:    *pollWait,
		HeartbeatInterval:  time.Duration(*heartbeatSec) * time.Second,
		AllowRestoreDrills: *restoreDrills,
	})
	if err != nil {
		return err
	}

	if *once {
		_, err := agent.PollOnce(ctx, *pollWait)
		return err
	}
	return agent.Run(ctx)
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
