package pgbackrest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type AgentConfig struct {
	ServerURL          string
	Token              string
	WorkDir            string
	PGDataPath         string
	PGPort             int
	PGUser             string
	PGSocket           string
	BinaryPath         string
	ControldataBinary  string
	PollWaitSeconds    int
	HeartbeatInterval  time.Duration
	HTTPClient         *http.Client
	EnvLookup          func(string) string
	AllowRestoreDrills bool
}

type claimedJobPayload struct {
	JobID            string           `json:"jobId"`
	RunID            string           `json:"runId"`
	ServerID         string           `json:"serverId"`
	LeaseID          string           `json:"leaseId"`
	LeaseExpiresAt   string           `json:"leaseExpiresAt"`
	Action           string           `json:"action"`
	BackupType       string           `json:"backupType"`
	BackupLabel      string           `json:"backupLabel"`
	SystemIdentifier string           `json:"systemIdentifier"`
	Repository       RepositoryConfig `json:"repository"`
}

type heartbeatResponse struct {
	CancelRequested bool   `json:"cancelRequested"`
	LeaseExpiresAt  string `json:"leaseExpiresAt"`
}

type Agent struct {
	cfg        AgentConfig
	runner     *Runner
	client     *http.Client
	serverBase string
	hostname   string

	mu              sync.Mutex
	cachedVersion   string
	versionCachedAt time.Time
	lastLogPrunedAt time.Time
}

func NewAgent(cfg AgentConfig) (*Agent, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if base == "" {
		return nil, errors.New("--server-url (or PGONE_SERVER_URL) is required")
	}
	tok := strings.TrimSpace(cfg.Token)
	if !strings.HasPrefix(tok, "pga_") {
		return nil, errors.New("--token (or PGONE_AGENT_TOKEN) must be a valid pga_ token")
	}
	pgData, err := cleanSafeAbsPath(cfg.PGDataPath, "--pg-data")
	if err != nil {
		return nil, err
	}
	workDir := strings.TrimSpace(cfg.WorkDir)
	if workDir == "" {
		workDir = filepath.Join(os.TempDir(), "pg-one-agent")
	}
	workDir, err = filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, fmt.Errorf("create agent work-dir: %w", err)
	}

	if cfg.PollWaitSeconds <= 0 {
		cfg.PollWaitSeconds = 20
	} else if cfg.PollWaitSeconds > 25 {
		cfg.PollWaitSeconds = 25
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 15 * time.Second
	}
	cfg.PGDataPath = pgData
	cfg.WorkDir = workDir
	cfg.Token = tok

	runner := NewRunner(cfg.BinaryPath)
	if strings.TrimSpace(cfg.ControldataBinary) != "" {
		runner.ControldataBinary = strings.TrimSpace(cfg.ControldataBinary)
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 40 * time.Second}
	}
	host, _ := os.Hostname()

	return &Agent{
		cfg:        cfg,
		runner:     runner,
		client:     httpClient,
		serverBase: base,
		hostname:   host,
	}, nil
}

// Run loops outbound long-polling against the control plane with bounded exponential backoff on
// transient network errors until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	backoff := 500 * time.Millisecond
	const maxBackoff = 15 * time.Second

	slog.Info("pg-one agent started",
		"server_url", a.serverBase,
		"pg_data", a.cfg.PGDataPath,
		"work_dir", a.cfg.WorkDir,
	)

	for {
		if ctx.Err() != nil {
			return nil
		}
		_, err := a.PollOnce(ctx, a.cfg.PollWaitSeconds)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			slog.Warn("pg-one agent poll error", "error", RedactOutput(err.Error()), "retry_in", backoff.String())
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}
		backoff = 500 * time.Millisecond
	}
}

// PollOnce performs a single claim cycle (waiting up to waitSeconds for a job) and executes the
// claimed job if one was returned. Returns executed=true when a job was claimed and processed.
func (a *Agent) PollOnce(ctx context.Context, waitSeconds int) (bool, error) {
	a.maybePruneWorkDirLogs(false)
	ver := a.cachedOrProbeVersion(ctx)
	localSysID, _ := a.runner.ReadSystemIdentifier(ctx, a.cfg.PGDataPath)

	claimBody := map[string]any{
		"hostname":          a.hostname,
		"pgbackrestVersion": ver,
		"pgDataPath":        a.cfg.PGDataPath,
		"systemIdentifier":  localSysID,
		"waitSeconds":       waitSeconds,
	}
	status, rawResp, err := a.postJSON(ctx, "/api/v1/agent/jobs/claim", claimBody)
	if err != nil {
		return false, err
	}
	if status == http.StatusNoContent {
		return false, nil
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("claim failed (HTTP %d): %s", status, RedactOutput(string(rawResp)))
	}

	var job claimedJobPayload
	if err := json.Unmarshal(rawResp, &job); err != nil {
		return false, fmt.Errorf("decode claimed job: %w", err)
	}

	a.executeAndReport(ctx, job, localSysID)
	a.maybePruneWorkDirLogs(true)
	return true, nil
}

const (
	agentVersionCacheTTL = 10 * time.Minute
	agentLogPrunePeriod  = 15 * time.Minute
	agentLogRetentionAge = 14 * 24 * time.Hour
	agentLogMaxBytes     = 10 << 20 // 10 MiB per log file
	agentLogKeepTailByte = 2 << 20  // retain newest 2 MiB on truncation
)

func (a *Agent) cachedOrProbeVersion(ctx context.Context) string {
	now := time.Now()
	a.mu.Lock()
	if a.cachedVersion != "" && now.Sub(a.versionCachedAt) < agentVersionCacheTTL {
		v := a.cachedVersion
		a.mu.Unlock()
		return v
	}
	a.mu.Unlock()

	ver, err := a.runner.Version(ctx)
	if err != nil || strings.TrimSpace(ver) == "" {
		a.mu.Lock()
		prev := a.cachedVersion
		a.mu.Unlock()
		return prev
	}
	a.mu.Lock()
	a.cachedVersion = ver
	a.versionCachedAt = now
	a.mu.Unlock()
	return ver
}

// PruneWorkDirLogs removes stale (>14d) pgBackRest log files under <workDir>/logs and tail-truncates
// any single .log file exceeding maxLogBytes down to keepTailBytes so archive-push logs never fill disk.
func PruneWorkDirLogs(workDir string, now time.Time, maxAge time.Duration, maxLogBytes, keepTailBytes int64) {
	logDir := filepath.Join(workDir, "logs")
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".log") {
			continue
		}
		fullPath := filepath.Join(logDir, entry.Name())
		info, sErr := entry.Info()
		if sErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(fullPath)
			continue
		}
		if maxLogBytes > 0 && info.Size() > maxLogBytes && keepTailBytes > 0 && keepTailBytes < maxLogBytes {
			truncateLogFileTail(fullPath, info.Size(), keepTailBytes)
		}
	}
}

func truncateLogFileTail(path string, currentSize, keepTailBytes int64) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	offset := currentSize - keepTailBytes
	if offset < 0 {
		offset = 0
	}
	tail := make([]byte, currentSize-offset)
	n, rErr := io.ReadFull(io.NewSectionReader(f, offset, currentSize-offset), tail)
	_ = f.Close()
	if rErr != nil && !errors.Is(rErr, io.ErrUnexpectedEOF) && !errors.Is(rErr, io.EOF) {
		return
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, tail[:n], 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	_ = os.Rename(tmpPath, path)
}

func (a *Agent) maybePruneWorkDirLogs(force bool) {
	now := time.Now()
	a.mu.Lock()
	if !force && !a.lastLogPrunedAt.IsZero() && now.Sub(a.lastLogPrunedAt) < agentLogPrunePeriod {
		a.mu.Unlock()
		return
	}
	a.lastLogPrunedAt = now
	a.mu.Unlock()

	PruneWorkDirLogs(a.cfg.WorkDir, now, agentLogRetentionAge, agentLogMaxBytes, agentLogKeepTailByte)
}

func (a *Agent) executeAndReport(parentCtx context.Context, job claimedJobPayload, localSysID string) {
	slog.Info("pg-one agent claimed job", "job_id", job.JobID, "action", job.Action, "backup_type", job.BackupType)

	hbCtx, stopHB := context.WithCancel(parentCtx)
	execCtx, cancelExec := context.WithCancel(hbCtx)
	defer cancelExec()

	var cancelledByAdmin atomic.Bool
	hbDone := make(chan struct{})
	defer func() {
		stopHB()
		<-hbDone
	}()

	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(a.cfg.HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				reqCtx, reqCancel := context.WithTimeout(parentCtx, 10*time.Second)
				st, respBytes, hbErr := a.postJSON(reqCtx, "/api/v1/agent/jobs/"+job.JobID+"/heartbeat", map[string]any{
					"leaseId": job.LeaseID,
				})
				reqCancel()
				if hbErr != nil {
					continue
				}
				if st == http.StatusConflict {
					// Lease lost on control plane -> terminate child command immediately.
					cancelExec()
					return
				}
				if st == http.StatusOK {
					var hb heartbeatResponse
					if json.Unmarshal(respBytes, &hb) == nil && hb.CancelRequested {
						cancelledByAdmin.Store(true)
						cancelExec()
					}
				}
			}
		}
	}()

	outcome := a.runLocalCommand(execCtx, job, localSysID)
	cancelExec()

	if cancelledByAdmin.Load() {
		outcome["cancelled"] = true
		outcome["commandOk"] = false
		outcome["errorCode"] = "cancelled"
		outcome["errorSummary"] = "Backup terminated on agent host via administrator cancel signal."
	}
	outcome["leaseId"] = job.LeaseID

	// Retry reporting completion while keeping lease heartbeats alive so a brief control-plane
	// restart or network blip never orphans a completed backup into needs_reconciliation.
	backoffs := []time.Duration{0, 200 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second}
	var lastStatus int
	var lastBody []byte
	var lastErr error
	for attempt, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-parentCtx.Done():
				timer.Stop()
				break
			case <-timer.C:
			}
		}
		reportCtx, reportCancel := context.WithTimeout(context.Background(), 15*time.Second)
		st, respBytes, err := a.postJSON(reportCtx, "/api/v1/agent/jobs/"+job.JobID+"/complete", outcome)
		reportCancel()
		if err == nil && st == http.StatusOK {
			return
		}
		lastStatus, lastBody, lastErr = st, respBytes, err
		// Stop retrying on terminal client errors (except 408/429).
		if err == nil && st >= 400 && st < 500 && st != http.StatusRequestTimeout && st != http.StatusTooManyRequests {
			break
		}
		if parentCtx.Err() != nil || attempt == len(backoffs)-1 {
			break
		}
	}
	slog.Warn("pg-one agent complete report failed",
		"job_id", job.JobID,
		"status", lastStatus,
		"error", lastErr,
		"body", RedactOutput(string(lastBody)),
	)
}

func (a *Agent) runLocalCommand(ctx context.Context, job claimedJobPayload, localSysID string) map[string]any {
	if job.Action == "restore_drill" && !a.cfg.AllowRestoreDrills {
		return failureMap("restore_drill", "restore_drills_disabled", errors.New("Start the agent with --allow-restore-drills to run an isolated restore."), nil)
	}
	// 1. Verify PostgreSQL cluster system_identifier matches expected server identity when known.
	if job.SystemIdentifier != "" {
		if localSysID == "" {
			sysID, err := a.runner.ReadSystemIdentifier(ctx, a.cfg.PGDataPath)
			if err != nil {
				return map[string]any{
					"commandOk":    false,
					"failedStage":  "identity_check",
					"errorCode":    "identity_unreadable",
					"errorSummary": RedactOutput(err.Error()),
				}
			}
			localSysID = sysID
		}
		if localSysID != job.SystemIdentifier {
			return map[string]any{
				"commandOk":   false,
				"failedStage": "identity_check",
				"errorCode":   "system_identifier_mismatch",
				"errorSummary": fmt.Sprintf(
					"Local PostgreSQL system_identifier (%s) does not match registered server (%s).",
					localSysID, job.SystemIdentifier,
				),
			}
		}
	}

	// 2. Render controlled 0600 pgbackrest.conf inside agent work-dir.
	confPath := filepath.Join(a.cfg.WorkDir, "pgbackrest.conf")
	logDir := filepath.Join(a.cfg.WorkDir, "logs")
	spoolDir := filepath.Join(a.cfg.WorkDir, "spool")
	_ = os.MkdirAll(logDir, 0o700)
	_ = os.MkdirAll(spoolDir, 0o700)

	secrets, err := WriteConfigFile(confPath, RenderOptions{
		Repository: job.Repository,
		PGDataPath: a.cfg.PGDataPath,
		PGPort:     a.cfg.PGPort,
		PGUser:     a.cfg.PGUser,
		PGSocket:   a.cfg.PGSocket,
		LogPath:    logDir,
		SpoolPath:  spoolDir,
		EnvLookup:  a.cfg.EnvLookup,
	})
	if err != nil {
		return map[string]any{
			"commandOk":    false,
			"failedStage":  "config_render",
			"errorCode":    "config_render_failed",
			"errorSummary": RedactOutput(err.Error()),
		}
	}

	stanza := job.Repository.Stanza
	repoNum := job.Repository.RepoNumber

	// Capture existing backup labels before running `backup` so we can pinpoint the newly created set.
	priorLabels := make(map[string]bool)
	if job.Action == "backup" {
		if preSnap, preErr := a.runner.Info(ctx, confPath, stanza, repoNum, secrets...); preErr == nil && preSnap != nil {
			for _, b := range preSnap.Backups {
				priorLabels[b.Label] = true
			}
		}
	}

	// 3. Execute whitelisted pgBackRest action.
	var cmdErr error
	var syncCheckErr error
	walArchiveOK := false

	switch job.Action {
	case "restore_drill":
		if err := a.restoreDrill(ctx, confPath, job, secrets); err != nil {
			return failureMap("restore_drill", "restore_drill_failed", err, secrets)
		}
		return map[string]any{"commandOk": true}

	case "verify_and_init":
		if _, verErr := a.runner.Version(ctx); verErr != nil {
			return failureMap("binary_check", "pgbackrest_unavailable", verErr, secrets)
		}
		if scErr := a.runner.StanzaCreate(ctx, confPath, stanza, secrets...); scErr != nil {
			return failureMap("stanza_create", "stanza_create_failed", scErr, secrets)
		}
		if chkErr := a.runner.Check(ctx, confPath, stanza, secrets...); chkErr != nil {
			snap, _ := a.runner.Info(ctx, confPath, stanza, repoNum, secrets...)
			out := failureMap("archive_check", "archive_check_failed", chkErr, secrets)
			if snap != nil {
				out["snapshot"] = snap
			}
			return out
		}
		walArchiveOK = true

	case "backup":
		cmdErr = a.runner.Backup(ctx, confPath, stanza, repoNum, job.BackupType, secrets...)
		if cmdErr == nil {
			walArchiveOK = true
		}

	case "sync_info":
		if chkErr := a.runner.Check(ctx, confPath, stanza, secrets...); chkErr == nil {
			walArchiveOK = true
		} else {
			syncCheckErr = chkErr
		}

	default:
		return map[string]any{
			"commandOk":    false,
			"failedStage":  "dispatch",
			"errorCode":    "unsupported_action",
			"errorSummary": fmt.Sprintf("Unsupported agent backup action %q", job.Action),
		}
	}

	// 4. Always fetch structured `pgbackrest info --output=json` after execution when possible.
	infoCtx, infoCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer infoCancel()
	snap, infoErr := a.runner.Info(infoCtx, confPath, stanza, repoNum, secrets...)

	if cmdErr != nil {
		out := failureMap(job.Action, mapStageErrorCode(cmdErr), cmdErr, secrets)
		if snap != nil {
			out["snapshot"] = snap
		}
		return out
	}
	if infoErr != nil {
		return failureMap("info", "info_failed", infoErr, secrets)
	}

	var producedLabel string
	if job.Action == "backup" && snap != nil {
		for _, b := range snap.Backups {
			if !b.Error && !priorLabels[b.Label] {
				producedLabel = b.Label
			}
		}
		if producedLabel == "" && len(snap.Backups) > 0 {
			last := snap.Backups[len(snap.Backups)-1]
			if !last.Error {
				producedLabel = last.Label
			}
		}
	}

	out := map[string]any{
		"commandOk":     true,
		"walArchiveOk":  walArchiveOK,
		"producedLabel": producedLabel,
		"snapshot":      snap,
	}
	if syncCheckErr != nil {
		summary := RedactOutput(syncCheckErr.Error(), secrets...)
		out["errorCode"] = "archive_check_failed"
		out["errorSummary"] = summary
		out["logExcerpt"] = summary
	}
	return out
}

func (a *Agent) postJSON(ctx context.Context, path string, payload any) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.serverBase+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func failureMap(stage, code string, err error, secrets []string) map[string]any {
	var cf *CommandFailure
	if errors.As(err, &cf) && cf.Stage != "" {
		stage = cf.Stage
	}
	summary := RedactOutput(err.Error(), secrets...)
	return map[string]any{
		"commandOk":    false,
		"walArchiveOk": false,
		"failedStage":  stage,
		"errorCode":    code,
		"errorSummary": summary,
		"logExcerpt":   summary,
	}
}

func mapStageErrorCode(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "archive"):
		return "archive_check_failed"
	case strings.Contains(msg, "permission") || strings.Contains(msg, "accessdenied") || strings.Contains(msg, "403"):
		return "repository_permission_denied"
	default:
		return "backup_command_failed"
	}
}
