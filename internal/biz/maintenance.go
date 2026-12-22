package biz

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/hstarorg/pg-one/internal/data"
)

const (
	DefaultQueryHistoryRetentionDays = 30
	revokedSessionGrace              = 24 * time.Hour
	maintenanceSweepInterval         = 1 * time.Hour
)

// Maintenance runs periodic background retention sweeps over local SQLite metadata
// (expired/revoked sessions and expired query_history across active and retired servers).
type Maintenance struct {
	auth          *data.AuthStore
	queryHistory  *data.QueryHistoryStore
	retentionDays int
	wg            sync.WaitGroup
}

func NewMaintenance(
	auth *data.AuthStore,
	queryHistory *data.QueryHistoryStore,
	queryHistoryRetentionDays int,
) *Maintenance {
	if queryHistoryRetentionDays <= 0 {
		queryHistoryRetentionDays = DefaultQueryHistoryRetentionDays
	}
	return &Maintenance{
		auth:          auth,
		queryHistory:  queryHistory,
		retentionDays: queryHistoryRetentionDays,
	}
}

func (m *Maintenance) Start(ctx context.Context) {
	m.RunOnce(ctx, time.Now().UTC())
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(maintenanceSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.RunOnce(ctx, now.UTC())
			}
		}
	}()
}

func (m *Maintenance) RunOnce(ctx context.Context, now time.Time) {
	if m == nil || ctx.Err() != nil {
		return
	}
	nowUTC := now.UTC()
	if m.auth != nil {
		if _, err := m.auth.PruneExpiredSessions(ctx, nowUTC, revokedSessionGrace); err != nil && ctx.Err() == nil {
			slog.Warn("prune expired sessions failed", "error", err)
		}
	}
	if m.queryHistory != nil {
		cutoff := nowUTC.Add(-time.Duration(m.retentionDays) * 24 * time.Hour)
		if _, err := m.queryHistory.PruneOlderThan(ctx, cutoff); err != nil && ctx.Err() == nil {
			slog.Warn("prune query history failed", "error", err)
		}
	}
}

func (m *Maintenance) Wait() {
	if m == nil {
		return
	}
	m.wg.Wait()
}
