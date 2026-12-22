package biz

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/infra/pgbackrest"
)

var (
	ErrAgentUnauthorized       = errors.New("backup agent token invalid")
	ErrBackupRepoNotConfigured = errors.New("backup repository is not configured")
	ErrBackupRepoNotReady      = errors.New("backup repository must pass verification before running backups")
	ErrFullBackupRequiredFirst = errors.New("run a Full backup before triggering a Differential backup")
	ErrBackupNeedsReconcile    = errors.New("previous backup outcome awaits reconciliation; reconcile or sync info before starting a new backup")
	ErrBackupSetNotFound       = errors.New("backup set not found")
	ErrBackupLeaseConflict     = errors.New("backup job lease is no longer active")
)

const (
	agentOnlineThreshold = 60 * time.Second
	agentLeaseTTL        = 60 * time.Second
	defaultLongPollWait  = 20 * time.Second
	maxLongPollWait      = 25 * time.Second
	schedulerTick        = 2 * time.Second
)

// ============================================================================
// DTOs & Requests (Web Control Plane + Agent Pull Protocol)
// ============================================================================

type BackupAgentStatusDTO struct {
	Configured        bool   `json:"configured"`
	Online            bool   `json:"online"`
	TokenPrefix       string `json:"tokenPrefix,omitempty"`
	Hostname          string `json:"hostname,omitempty"`
	PGBackRestVersion string `json:"pgbackrestVersion,omitempty"`
	PGDataPath        string `json:"pgDataPath,omitempty"`
	SystemIdentifier  string `json:"systemIdentifier,omitempty"`
	IdentityMatch     *bool  `json:"identityMatch,omitempty"`
	LastSeenAt        string `json:"lastSeenAt,omitempty"`
	RotatedAt         string `json:"rotatedAt,omitempty"`
}

type IssueAgentTokenResponse struct {
	Token          string               `json:"token"`
	Agent          BackupAgentStatusDTO `json:"agent"`
	StartupCommand string               `json:"startupCommand"`
	ArchiveSnippet string               `json:"archiveSnippet"`
}

type BackupRepositoryDTO struct {
	ID            string                      `json:"id"`
	ServerID      string                      `json:"serverId"`
	Stanza        string                      `json:"stanza"`
	RepoNumber    int                         `json:"repoNumber"`
	Kind          string                      `json:"kind"`
	Config        pgbackrest.RepositoryConfig `json:"config"`
	CredentialRef string                      `json:"credentialRef,omitempty"`
	RetentionFull int                         `json:"retentionFull"`
	WALArchiveOK  bool                        `json:"walArchiveOk"`
	Status        string                      `json:"status"`
	VerifiedAt    string                      `json:"verifiedAt,omitempty"`
	LastInfoAt    string                      `json:"lastInfoAt,omitempty"`
	LastError     string                      `json:"lastError,omitempty"`
	IsCachedView  bool                        `json:"isCachedView"`
	UpdatedAt     string                      `json:"updatedAt"`
	RetiredAt     string                      `json:"retiredAt,omitempty"`
}

type SaveRepositoryRequest struct {
	Stanza        string `json:"stanza"`
	Kind          string `json:"kind"`
	RetentionFull int    `json:"retentionFull"`
	RepoPath      string `json:"repoPath,omitempty"`
	S3Bucket      string `json:"s3Bucket,omitempty"`
	S3Region      string `json:"s3Region,omitempty"`
	S3Endpoint    string `json:"s3Endpoint,omitempty"`
	S3PathPrefix  string `json:"s3PathPrefix,omitempty"`
	S3URIStyle    string `json:"s3UriStyle,omitempty"`
	S3VerifyTLS   *bool  `json:"s3VerifyTls,omitempty"`
	S3AuthMode    string `json:"s3AuthMode,omitempty"`
	S3KeyEnv      string `json:"s3KeyEnv,omitempty"`
	S3SecretEnv   string `json:"s3SecretEnv,omitempty"`
}

type BackupScheduleItemInput struct {
	BackupType string `json:"backupType"` // "full" | "diff"
	WeekDays   []int  `json:"weekDays"`
	LocalTime  string `json:"localTime"`
	Enabled    bool   `json:"enabled"`
}

type SaveSchedulesRequest struct {
	Timezone  string                    `json:"timezone"`
	Schedules []BackupScheduleItemInput `json:"schedules"`
}

type BackupScheduleDTO struct {
	ID               string `json:"id"`
	BackupType       string `json:"backupType"`
	WeekDays         []int  `json:"weekDays"`
	LocalTime        string `json:"localTime"`
	Timezone         string `json:"timezone"`
	Enabled          bool   `json:"enabled"`
	NextRunAt        string `json:"nextRunAt,omitempty"`
	LastTriggeredFor string `json:"lastTriggeredFor,omitempty"`
	UpdatedAt        string `json:"updatedAt"`
}

type RestoreDrillDTO struct {
	ID          string `json:"id"`
	BackupSetID string `json:"backupSetId"`
	VerifiedBy  string `json:"verifiedBy"`
	VerifiedAt  string `json:"verifiedAt"`
	Outcome     string `json:"outcome"`
	Notes       string `json:"notes"`
}

type BackupSetDTO struct {
	ID            string           `json:"id"`
	RepositoryID  string           `json:"repositoryId"`
	Label         string           `json:"label"`
	BackupType    string           `json:"backupType"`
	ParentLabel   string           `json:"parentLabel,omitempty"`
	StartedAt     string           `json:"startedAt"`
	StoppedAt     string           `json:"stoppedAt,omitempty"`
	SizeBytes     int64            `json:"sizeBytes"`
	RepoSizeBytes int64            `json:"repoSizeBytes"`
	ArchiveStart  string           `json:"archiveStart,omitempty"`
	ArchiveStop   string           `json:"archiveStop,omitempty"`
	Availability  string           `json:"availability"`
	ObservedAt    string           `json:"observedAt"`
	LatestDrill   *RestoreDrillDTO `json:"latestDrill,omitempty"`
	RestoreGuide  RestoreGuideDTO  `json:"restoreGuide"`
}

type RestoreGuideDTO struct {
	BackupLabel       string   `json:"backupLabel"`
	Stanza            string   `json:"stanza"`
	RepositorySummary string   `json:"repositorySummary"`
	PGCompatibility   string   `json:"pgCompatibility"`
	Steps             []string `json:"steps"`
	CommandSnippet    string   `json:"commandSnippet"`
}

type TriggerBackupRunRequest struct {
	Action      string `json:"action"`               // "backup" (default) | "sync_info"
	BackupType  string `json:"backupType,omitempty"` // "full" | "diff"
	BackupSetID string `json:"backupSetId,omitempty"`
}

type BackupRunDTO struct {
	ID                 string `json:"id"`
	JobID              string `json:"jobId"`
	ServerID           string `json:"serverId"`
	RepositoryID       string `json:"repositoryId"`
	Source             string `json:"source"`
	Action             string `json:"action"`
	RequestedType      string `json:"requestedType,omitempty"`
	ActualType         string `json:"actualType,omitempty"`
	BackupSetID        string `json:"backupSetId,omitempty"`
	BackupSetLabel     string `json:"backupSetLabel,omitempty"`
	Status             string `json:"status"`
	LogExcerpt         string `json:"logExcerpt,omitempty"`
	SkipReason         string `json:"skipReason,omitempty"`
	ErrorCode          string `json:"errorCode,omitempty"`
	ErrorMessage       string `json:"errorMessage,omitempty"`
	ScheduledFor       string `json:"scheduledFor,omitempty"`
	ClaimedAt          string `json:"claimedAt,omitempty"`
	FinishedAt         string `json:"finishedAt,omitempty"`
	DurationMs         *int64 `json:"durationMs,omitempty"`
	ReconciledBy       string `json:"reconciledBy,omitempty"`
	ReconciledAt       string `json:"reconciledAt,omitempty"`
	ReconciliationNote string `json:"reconciliationNote,omitempty"`
	CreatedAt          string `json:"createdAt"`
}

type RecordRestoreDrillRequest struct {
	Outcome    string `json:"outcome"`
	VerifiedAt string `json:"verifiedAt,omitempty"`
	Notes      string `json:"notes"`
}

type BackupRunPageDTO struct {
	Runs       []BackupRunDTO `json:"runs"`
	HasMore    bool           `json:"hasMore"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

type BackupOverviewDTO struct {
	ServerID             string                `json:"serverId"`
	ServerName           string                `json:"serverName"`
	SystemIdentifier     string                `json:"systemIdentifier,omitempty"`
	PGVersion            string                `json:"pgVersion,omitempty"`
	Agent                BackupAgentStatusDTO  `json:"agent"`
	Repository           *BackupRepositoryDTO  `json:"repository,omitempty"`
	RetiredRepositories  []BackupRepositoryDTO `json:"retiredRepositories"`
	Schedules            []BackupScheduleDTO   `json:"schedules"`
	Sets                 []BackupSetDTO        `json:"sets"`
	Runs                 []BackupRunDTO        `json:"runs"`
	RunsHasMore          bool                  `json:"runsHasMore,omitempty"`
	RunsNextCursor       string                `json:"runsNextCursor,omitempty"`
	HasFullBackup        bool                  `json:"hasFullBackup"`
	AwaitingReconcile    bool                  `json:"awaitingReconcile"`
	ArchiveConfigSnippet string                `json:"archiveConfigSnippet"`
}

// Agent Pull DTOs

type BackupTargetSnapshot struct {
	ServerID         string `json:"serverId"`
	ServerName       string `json:"serverName"`
	TargetRevision   int64  `json:"targetRevision"`
	SystemIdentifier string `json:"systemIdentifier,omitempty"`
	RepositoryID     string `json:"repositoryId"`
	Stanza           string `json:"stanza"`
}

type BackupJobPayload struct {
	Action      string                      `json:"action"` // "verify_and_init" | "backup" | "sync_info"
	BackupType  string                      `json:"backupType,omitempty"`
	BackupLabel string                      `json:"backupLabel,omitempty"`
	Repository  pgbackrest.RepositoryConfig `json:"repository"`
}

type AgentClaimRequest struct {
	Hostname          string `json:"hostname,omitempty"`
	PGBackRestVersion string `json:"pgbackrestVersion,omitempty"`
	PGDataPath        string `json:"pgDataPath,omitempty"`
	SystemIdentifier  string `json:"systemIdentifier,omitempty"`
	WaitSeconds       *int   `json:"waitSeconds,omitempty"`
}

type AgentClaimedJobDTO struct {
	JobID            string                      `json:"jobId"`
	RunID            string                      `json:"runId"`
	ServerID         string                      `json:"serverId"`
	LeaseID          string                      `json:"leaseId"`
	LeaseExpiresAt   string                      `json:"leaseExpiresAt"`
	Action           string                      `json:"action"`
	BackupType       string                      `json:"backupType,omitempty"`
	BackupLabel      string                      `json:"backupLabel,omitempty"`
	SystemIdentifier string                      `json:"systemIdentifier,omitempty"`
	Repository       pgbackrest.RepositoryConfig `json:"repository"`
}

type AgentHeartbeatRequest struct {
	LeaseID         string `json:"leaseId"`
	ProgressExcerpt string `json:"progressExcerpt,omitempty"`
}

type AgentHeartbeatResponse struct {
	CancelRequested bool   `json:"cancelRequested"`
	LeaseExpiresAt  string `json:"leaseExpiresAt"`
}

type AgentCompleteRequest struct {
	LeaseID       string                     `json:"leaseId"`
	CommandOK     bool                       `json:"commandOk"`
	WALArchiveOK  bool                       `json:"walArchiveOk"`
	Cancelled     bool                       `json:"cancelled,omitempty"`
	FailedStage   string                     `json:"failedStage,omitempty"`
	ErrorCode     string                     `json:"errorCode,omitempty"`
	ErrorSummary  string                     `json:"errorSummary,omitempty"`
	LogExcerpt    string                     `json:"logExcerpt,omitempty"`
	ProducedLabel string                     `json:"producedLabel,omitempty"`
	Snapshot      *pgbackrest.StanzaSnapshot `json:"snapshot,omitempty"`
}

// ============================================================================
// Backups Service
// ============================================================================

type Backups struct {
	store        *data.BackupStore
	servers      *data.ServerStore
	publicOrigin string

	mu           sync.Mutex
	serverWakes  map[string]chan struct{}
	schedWake    chan struct{}
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
	wg           sync.WaitGroup
	nowFn        func() time.Time
}

func NewBackups(store *data.BackupStore, servers *data.ServerStore, publicOrigin string) *Backups {
	return &Backups{
		store:        store,
		servers:      servers,
		publicOrigin: strings.TrimRight(strings.TrimSpace(publicOrigin), "/"),
		serverWakes:  make(map[string]chan struct{}),
		schedWake:    make(chan struct{}, 1),
		shutdownCh:   make(chan struct{}),
		nowFn:        func() time.Time { return time.Now().UTC() },
	}
}

// Shutdown wakes all active agent long-poll requests immediately so HTTP connections drain cleanly.
func (b *Backups) Shutdown() {
	b.shutdownOnce.Do(func() {
		close(b.shutdownCh)
	})
}

// Wait blocks until the background backup scheduler goroutine exits.
func (b *Backups) Wait() {
	b.wg.Wait()
}

func (b *Backups) now() time.Time {
	b.mu.Lock()
	fn := b.nowFn
	b.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func (b *Backups) SetClockForTest(fn func() time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nowFn = fn
}

func (b *Backups) TriggerSchedulerTick() {
	select {
	case b.schedWake <- struct{}{}:
	default:
	}
}

func (b *Backups) subscribeServerWake(serverID string) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch, ok := b.serverWakes[serverID]
	if !ok {
		ch = make(chan struct{})
		b.serverWakes[serverID] = ch
	}
	return ch
}

func (b *Backups) notifyServerAgent(serverID string) {
	b.mu.Lock()
	if ch, ok := b.serverWakes[serverID]; ok {
		close(ch)
		delete(b.serverWakes, serverID)
	}
	b.mu.Unlock()
}

// ============================================================================
// Web Control Plane Use Cases
// ============================================================================

func (b *Backups) GetOverview(ctx context.Context, serverID string) (BackupOverviewDTO, error) {
	srv, found, err := b.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return BackupOverviewDTO{}, err
	}
	if !found {
		return BackupOverviewDTO{}, ErrServerNotFound
	}

	now := b.now()
	agentRec, hasAgent, err := b.store.GetAgentByServer(ctx, srv.ID)
	if err != nil {
		return BackupOverviewDTO{}, err
	}
	agentDTO := toAgentStatusDTO(agentRec, hasAgent, srv.SystemIdentifier, now)

	// Query runs BEFORE repository/sets so that once a client sees a run in terminal state,
	// the returned repository status and backup sets are guaranteed to include that run's committed effects.
	runPage, err := b.store.ListRunsPage(ctx, srv.ID, "", 30)
	if err != nil {
		return BackupOverviewDTO{}, err
	}
	runDTOs := make([]BackupRunDTO, 0, len(runPage.Runs))
	for _, r := range runPage.Runs {
		runDTOs = append(runDTOs, toBackupRunDTO(r))
	}

	awaitRecon, err := b.store.HasNeedsReconciliationBackup(ctx, srv.ID)
	if err != nil {
		return BackupOverviewDTO{}, err
	}

	repoRec, hasRepo, err := b.store.GetActiveRepository(ctx, srv.ID)
	if err != nil {
		return BackupOverviewDTO{}, err
	}
	var repoDTO *BackupRepositoryDTO
	stanzaHint := sanitizeDefaultStanza(srv.Name)
	if hasRepo {
		dto := toRepositoryDTO(repoRec, agentDTO.Online)
		repoDTO = &dto
		stanzaHint = repoRec.Stanza
	}

	retiredRecs, err := b.store.ListRetiredRepositories(ctx, srv.ID)
	if err != nil {
		return BackupOverviewDTO{}, err
	}
	retiredDTOs := make([]BackupRepositoryDTO, 0, len(retiredRecs))
	for _, r := range retiredRecs {
		retiredDTOs = append(retiredDTOs, toRepositoryDTO(r, agentDTO.Online))
	}

	var schedDTOs []BackupScheduleDTO
	if hasRepo {
		schedRecs, sErr := b.store.ListSchedules(ctx, srv.ID, repoRec.ID)
		if sErr != nil {
			return BackupOverviewDTO{}, sErr
		}
		schedDTOs = make([]BackupScheduleDTO, 0, len(schedRecs))
		for _, s := range schedRecs {
			schedDTOs = append(schedDTOs, toScheduleDTO(s))
		}
	} else {
		schedDTOs = []BackupScheduleDTO{}
	}

	// Build repository lookup map (active + retired) so historical backup sets render accurate restore guides.
	repoCfgByID := make(map[string]pgbackrest.RepositoryConfig)
	if hasRepo && repoDTO != nil {
		repoCfgByID[repoRec.ID] = repoDTO.Config
	}
	for _, r := range retiredDTOs {
		repoCfgByID[r.ID] = r.Config
	}

	setRecs, err := b.store.ListSets(ctx, srv.ID, "")
	if err != nil {
		return BackupOverviewDTO{}, err
	}
	setDTOs := make([]BackupSetDTO, 0, len(setRecs))
	hasFull := false
	for _, s := range setRecs {
		if hasRepo && s.RepositoryID == repoRec.ID && s.BackupType == "full" && s.Availability == "available" {
			hasFull = true
		}
		cfg := repoCfgByID[s.RepositoryID]
		setDTOs = append(setDTOs, toBackupSetDTO(s, cfg))
	}

	return BackupOverviewDTO{
		ServerID:             srv.ID,
		ServerName:           srv.Name,
		SystemIdentifier:     srv.SystemIdentifier,
		PGVersion:            srv.PGVersion,
		Agent:                agentDTO,
		Repository:           repoDTO,
		RetiredRepositories:  retiredDTOs,
		Schedules:            schedDTOs,
		Sets:                 setDTOs,
		Runs:                 runDTOs,
		RunsHasMore:          runPage.HasMore,
		RunsNextCursor:       runPage.NextCursor,
		HasFullBackup:        hasFull,
		AwaitingReconcile:    awaitRecon,
		ArchiveConfigSnippet: buildArchiveSnippet(stanzaHint),
	}, nil
}

func (b *Backups) GetAgentStatus(ctx context.Context, serverID string) (BackupAgentStatusDTO, error) {
	srv, found, err := b.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return BackupAgentStatusDTO{}, err
	}
	if !found {
		return BackupAgentStatusDTO{}, ErrServerNotFound
	}
	agentRec, hasAgent, err := b.store.GetAgentByServer(ctx, srv.ID)
	if err != nil {
		return BackupAgentStatusDTO{}, err
	}
	return toAgentStatusDTO(agentRec, hasAgent, srv.SystemIdentifier, b.now()), nil
}

func (b *Backups) GetRepositories(ctx context.Context, serverID string) (*BackupRepositoryDTO, []BackupRepositoryDTO, error) {
	srv, found, err := b.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, ErrServerNotFound
	}
	agentRec, hasAgent, err := b.store.GetAgentByServer(ctx, srv.ID)
	if err != nil {
		return nil, nil, err
	}
	online := toAgentStatusDTO(agentRec, hasAgent, srv.SystemIdentifier, b.now()).Online

	var repoDTO *BackupRepositoryDTO
	if repoRec, hasRepo, rErr := b.store.GetActiveRepository(ctx, srv.ID); rErr != nil {
		return nil, nil, rErr
	} else if hasRepo {
		dto := toRepositoryDTO(repoRec, online)
		repoDTO = &dto
	}
	retiredRecs, err := b.store.ListRetiredRepositories(ctx, srv.ID)
	if err != nil {
		return nil, nil, err
	}
	retiredDTOs := make([]BackupRepositoryDTO, 0, len(retiredRecs))
	for _, r := range retiredRecs {
		retiredDTOs = append(retiredDTOs, toRepositoryDTO(r, online))
	}
	return repoDTO, retiredDTOs, nil
}

func (b *Backups) GetSchedules(ctx context.Context, serverID string) ([]BackupScheduleDTO, error) {
	srv, found, err := b.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrServerNotFound
	}
	repoRec, hasRepo, err := b.store.GetActiveRepository(ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	if !hasRepo {
		return []BackupScheduleDTO{}, nil
	}
	schedRecs, err := b.store.ListSchedules(ctx, srv.ID, repoRec.ID)
	if err != nil {
		return nil, err
	}
	out := make([]BackupScheduleDTO, 0, len(schedRecs))
	for _, s := range schedRecs {
		out = append(out, toScheduleDTO(s))
	}
	return out, nil
}

func (b *Backups) ListRuns(ctx context.Context, serverID string) ([]BackupRunDTO, error) {
	page, err := b.ListRunsPage(ctx, serverID, "", 30)
	if err != nil {
		return nil, err
	}
	return page.Runs, nil
}

func (b *Backups) ListRunsPage(ctx context.Context, serverID, cursor string, limit int) (BackupRunPageDTO, error) {
	srv, found, err := b.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return BackupRunPageDTO{}, err
	}
	if !found {
		return BackupRunPageDTO{}, ErrServerNotFound
	}
	page, err := b.store.ListRunsPage(ctx, srv.ID, strings.TrimSpace(cursor), limit)
	if err != nil {
		return BackupRunPageDTO{}, err
	}
	out := make([]BackupRunDTO, 0, len(page.Runs))
	for _, r := range page.Runs {
		out = append(out, toBackupRunDTO(r))
	}
	return BackupRunPageDTO{
		Runs:       out,
		HasMore:    page.HasMore,
		NextCursor: page.NextCursor,
	}, nil
}

func (b *Backups) ListSets(ctx context.Context, serverID string) ([]BackupSetDTO, error) {
	srv, found, err := b.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrServerNotFound
	}
	repoCfgByID := make(map[string]pgbackrest.RepositoryConfig)
	if repoRec, hasRepo, rErr := b.store.GetActiveRepository(ctx, srv.ID); rErr == nil && hasRepo {
		var cfg pgbackrest.RepositoryConfig
		_ = json.Unmarshal([]byte(repoRec.ConfigJSON), &cfg)
		repoCfgByID[repoRec.ID] = cfg
	}
	if retiredRecs, rErr := b.store.ListRetiredRepositories(ctx, srv.ID); rErr == nil {
		for _, r := range retiredRecs {
			var cfg pgbackrest.RepositoryConfig
			_ = json.Unmarshal([]byte(r.ConfigJSON), &cfg)
			repoCfgByID[r.ID] = cfg
		}
	}
	setRecs, err := b.store.ListSets(ctx, srv.ID, "")
	if err != nil {
		return nil, err
	}
	out := make([]BackupSetDTO, 0, len(setRecs))
	for _, s := range setRecs {
		out = append(out, toBackupSetDTO(s, repoCfgByID[s.RepositoryID]))
	}
	return out, nil
}

func (b *Backups) IssueOrRotateAgentToken(ctx context.Context, actor, serverID string) (IssueAgentTokenResponse, error) {
	srv, found, err := b.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return IssueAgentTokenResponse{}, err
	}
	if !found {
		return IssueAgentTokenResponse{}, ErrServerNotFound
	}

	rawBytes := make([]byte, 24)
	if _, err := rand.Read(rawBytes); err != nil {
		return IssueAgentTokenResponse{}, fmt.Errorf("generate agent token: %w", err)
	}
	plainToken := "pga_" + hex.EncodeToString(rawBytes)
	tokenPrefix := plainToken[:12] + "..."
	tokenHash := hashAgentToken(plainToken)

	now := b.now()
	_, hadAgent, _ := b.store.GetAgentByServer(ctx, srv.ID)
	action := "backup.agent_token_issued"
	detail := fmt.Sprintf("Issued backup agent pull token (%s) for server %q", tokenPrefix, srv.Name)
	if hadAgent {
		action = "backup.agent_token_rotated"
		detail = fmt.Sprintf("Rotated backup agent pull token (%s) for server %q; previous token revoked", tokenPrefix, srv.Name)
	}

	agentRec, err := b.store.UpsertAgentToken(ctx, srv.ID, tokenPrefix, tokenHash, data.AuditEventRecord{
		ServerID:  srv.ID,
		ActorType: "admin",
		ActorName: actor,
		Action:    action,
		Outcome:   "succeeded",
		Target:    srv.Name,
		Detail:    detail,
	}, now)
	if err != nil {
		return IssueAgentTokenResponse{}, err
	}

	stanzaHint := sanitizeDefaultStanza(srv.Name)
	if repo, ok, _ := b.store.GetActiveRepository(ctx, srv.ID); ok {
		stanzaHint = repo.Stanza
	}
	serverURL := b.publicOrigin
	if serverURL == "" {
		serverURL = "http://127.0.0.1:5000"
	}
	pgDataExample := "/var/lib/postgresql/18/main"
	if agentRec.PGDataPath != "" {
		pgDataExample = agentRec.PGDataPath
	}

	return IssueAgentTokenResponse{
		Token: plainToken,
		Agent: toAgentStatusDTO(agentRec, true, srv.SystemIdentifier, now),
		StartupCommand: fmt.Sprintf(
			"./pg-one agent --server-url=%s --token=%s --pg-data=%s --work-dir=/var/lib/pg-one-agent",
			serverURL, plainToken, pgDataExample,
		),
		ArchiveSnippet: buildArchiveSnippet(stanzaHint),
	}, nil
}

func (b *Backups) SaveRepository(
	ctx context.Context,
	actor, serverID string,
	req SaveRepositoryRequest,
) (BackupRepositoryDTO, error) {
	srv, found, err := b.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return BackupRepositoryDTO{}, err
	}
	if !found {
		return BackupRepositoryDTO{}, ErrServerNotFound
	}

	cfg, err := pgbackrest.NormalizeAndValidateRepoConfig(pgbackrest.RepositoryConfig{
		Stanza:        req.Stanza,
		RepoNumber:    1,
		Kind:          req.Kind,
		RetentionFull: req.RetentionFull,
		RepoPath:      req.RepoPath,
		S3Bucket:      req.S3Bucket,
		S3Region:      req.S3Region,
		S3Endpoint:    req.S3Endpoint,
		S3PathPrefix:  req.S3PathPrefix,
		S3URIStyle:    req.S3URIStyle,
		S3VerifyTLS:   req.S3VerifyTLS,
		S3AuthMode:    req.S3AuthMode,
		S3KeyEnv:      req.S3KeyEnv,
		S3SecretEnv:   req.S3SecretEnv,
	})
	if err != nil {
		return BackupRepositoryDTO{}, mapRepoValidationErr(err)
	}

	var credRef string
	if cfg.Kind == pgbackrest.RepoKindS3 {
		if cfg.S3AuthMode == pgbackrest.S3AuthRole {
			credRef = "iam:instance-role"
		} else {
			credRef = fmt.Sprintf("env:%s,%s", cfg.S3KeyEnv, cfg.S3SecretEnv)
		}
	}

	replaceActive := true
	if cur, hasCur, curErr := b.store.GetActiveRepository(ctx, srv.ID); curErr == nil && hasCur {
		var curCfg pgbackrest.RepositoryConfig
		_ = json.Unmarshal([]byte(cur.ConfigJSON), &curCfg)
		if pgbackrest.StorageIdentityKey(curCfg) == pgbackrest.StorageIdentityKey(cfg) {
			replaceActive = false
			cfg.RepoNumber = cur.RepoNumber
		}
	}

	cfgBytes, _ := json.Marshal(cfg)
	now := b.now()
	detail := fmt.Sprintf("Configured %s backup repository (stanza %q, retention-full=%d)", strings.ToUpper(cfg.Kind), cfg.Stanza, cfg.RetentionFull)
	if !replaceActive {
		detail = fmt.Sprintf("Updated retention/settings in-place for %s repository (stanza %q, retention-full=%d)", strings.ToUpper(cfg.Kind), cfg.Stanza, cfg.RetentionFull)
	}

	saved, err := b.store.SaveRepository(ctx, data.BackupRepositoryRecord{
		ServerID:      srv.ID,
		Stanza:        cfg.Stanza,
		RepoNumber:    cfg.RepoNumber,
		Kind:          cfg.Kind,
		ConfigJSON:    string(cfgBytes),
		CredentialRef: credRef,
		RetentionFull: cfg.RetentionFull,
	}, replaceActive, data.AuditEventRecord{
		ServerID:  srv.ID,
		ActorType: "admin",
		ActorName: actor,
		Action:    "backup.repository_saved",
		Outcome:   "succeeded",
		Target:    cfg.Stanza,
		Detail:    detail,
	}, now)
	if err != nil {
		return BackupRepositoryDTO{}, err
	}

	agentRec, hasAgent, _ := b.store.GetAgentByServer(ctx, srv.ID)
	agentDTO := toAgentStatusDTO(agentRec, hasAgent, srv.SystemIdentifier, now)
	return toRepositoryDTO(saved, agentDTO.Online), nil
}

func (b *Backups) VerifyAndInitRepository(
	ctx context.Context,
	actor, serverID, idempotencyKey string,
) (BackupRunDTO, error) {
	srv, found, err := b.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return BackupRunDTO{}, err
	}
	if !found {
		return BackupRunDTO{}, ErrServerNotFound
	}

	repo, hasRepo, err := b.store.GetActiveRepository(ctx, srv.ID)
	if err != nil {
		return BackupRunDTO{}, err
	}
	if !hasRepo {
		return BackupRunDTO{}, ErrBackupRepoNotConfigured
	}

	var repoCfg pgbackrest.RepositoryConfig
	if err := json.Unmarshal([]byte(repo.ConfigJSON), &repoCfg); err != nil {
		return BackupRunDTO{}, err
	}

	now := b.now()
	opKey := strings.TrimSpace(idempotencyKey)
	if opKey == "" {
		opKey = fmt.Sprintf("verify_%s_%d", repo.ID, now.UnixNano())
	}
	reqHash := hashBackupRequest(srv.ID, repo.ID, "verify_and_init", "")

	payloadBytes, _ := json.Marshal(BackupJobPayload{
		Action:     "verify_and_init",
		Repository: repoCfg,
	})
	snapBytes, _ := json.Marshal(BackupTargetSnapshot{
		ServerID:         srv.ID,
		ServerName:       srv.Name,
		TargetRevision:   int64(srv.TargetRevision),
		SystemIdentifier: srv.SystemIdentifier,
		RepositoryID:     repo.ID,
		Stanza:           repo.Stanza,
	})

	runRec, _, err := b.store.EnqueueRun(
		ctx,
		data.BackupRunRecord{
			ServerID:           srv.ID,
			RepositoryID:       repo.ID,
			Source:             "manual",
			Action:             "verify_and_init",
			RepositorySnapshot: repo.ConfigJSON,
		},
		data.JobRecord{
			ServerID:       srv.ID,
			Kind:           "backup",
			Status:         "queued",
			ActorType:      "admin",
			ActorName:      actor,
			OperationKey:   opKey,
			RequestHash:    reqHash,
			Payload:        string(payloadBytes),
			TargetSnapshot: string(snapBytes),
			AvailableAt:    now,
		},
		true,
		data.AuditEventRecord{
			ServerID:       srv.ID,
			ActorType:      "admin",
			ActorName:      actor,
			Action:         "backup.verify_requested",
			Outcome:        "succeeded",
			Target:         repo.Stanza,
			TargetSnapshot: string(snapBytes),
			Detail:         fmt.Sprintf("Queued stanza initialization and WAL archive verification for %q", repo.Stanza),
		},
		now,
	)
	if errors.Is(err, data.ErrIdempotencyConflict) {
		return BackupRunDTO{}, ErrIdempotencyConflict
	}
	if err != nil {
		return BackupRunDTO{}, err
	}

	b.notifyServerAgent(srv.ID)
	return toBackupRunDTO(runRec), nil
}

func (b *Backups) SaveSchedules(
	ctx context.Context,
	actor, serverID string,
	req SaveSchedulesRequest,
) ([]BackupScheduleDTO, error) {
	srv, found, err := b.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrServerNotFound
	}

	repo, hasRepo, err := b.store.GetActiveRepository(ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	if !hasRepo {
		return nil, ErrBackupRepoNotConfigured
	}
	if repo.Status != "active" {
		return nil, ErrBackupRepoNotReady
	}

	tz := strings.TrimSpace(req.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return nil, &FieldError{Field: "timezone", Message: "Select a valid IANA timezone (e.g. UTC, Asia/Shanghai, America/New_York)."}
	}

	now := b.now()
	seenTypes := make(map[string]bool)
	records := make([]data.BackupScheduleRecord, 0, len(req.Schedules))
	for _, item := range req.Schedules {
		bt := strings.ToLower(strings.TrimSpace(item.BackupType))
		if bt != pgbackrest.BackupTypeFull && bt != pgbackrest.BackupTypeDiff {
			return nil, &FieldError{Field: "backupType", Message: "Schedule backupType must be 'full' or 'diff'."}
		}
		if seenTypes[bt] {
			return nil, &FieldError{Field: "schedules", Message: fmt.Sprintf("Duplicate %s schedule entry.", bt)}
		}
		seenTypes[bt] = true

		if !item.Enabled && len(item.WeekDays) == 0 {
			continue
		}
		vs, vErr := pgbackrest.ValidateScheduleSpec(pgbackrest.ScheduleSpec{
			WeekDays:  item.WeekDays,
			LocalTime: item.LocalTime,
			Timezone:  tz,
		})
		if vErr != nil {
			return nil, &FieldError{Field: "schedules", Message: vErr.Error()}
		}

		var nextPtr *time.Time
		if item.Enabled {
			nextAt, nErr := pgbackrest.NextRunAt(pgbackrest.ScheduleSpec{
				WeekDays:  vs.WeekDays,
				LocalTime: vs.LocalTime,
				Timezone:  vs.Timezone,
			}, now)
			if nErr != nil {
				return nil, &FieldError{Field: "schedules", Message: nErr.Error()}
			}
			nextPtr = &nextAt
		}

		records = append(records, data.BackupScheduleRecord{
			ServerID:     srv.ID,
			RepositoryID: repo.ID,
			BackupType:   bt,
			WeekDays:     vs.WeekDays,
			LocalTime:    vs.LocalTime,
			Timezone:     vs.Timezone,
			Enabled:      item.Enabled,
			NextRunAt:    nextPtr,
		})
	}

	saved, err := b.store.SaveSchedules(ctx, srv.ID, repo.ID, records, data.AuditEventRecord{
		ServerID:  srv.ID,
		ActorType: "admin",
		ActorName: actor,
		Action:    "backup.schedules_saved",
		Outcome:   "succeeded",
		Target:    repo.Stanza,
		Detail:    fmt.Sprintf("Updated automatic backup schedules for stanza %q (%s)", repo.Stanza, tz),
	}, now)
	if err != nil {
		return nil, err
	}

	b.TriggerSchedulerTick()
	out := make([]BackupScheduleDTO, 0, len(saved))
	for _, s := range saved {
		out = append(out, toScheduleDTO(s))
	}
	return out, nil
}

func (b *Backups) TriggerManualRun(
	ctx context.Context,
	actor, serverID, idempotencyKey string,
	req TriggerBackupRunRequest,
) (BackupRunDTO, error) {
	srv, found, err := b.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return BackupRunDTO{}, err
	}
	if !found {
		return BackupRunDTO{}, ErrServerNotFound
	}

	repo, hasRepo, err := b.store.GetActiveRepository(ctx, srv.ID)
	if err != nil {
		return BackupRunDTO{}, err
	}
	if !hasRepo {
		return BackupRunDTO{}, ErrBackupRepoNotConfigured
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = "backup"
	}
	if action != "backup" && action != "sync_info" && action != "restore_drill" {
		return BackupRunDTO{}, &FieldError{Field: "action", Message: "Select backup, repository refresh, or restore drill."}
	}

	var backupType string
	var backupSetID, backupLabel string
	if action == "restore_drill" {
		if repo.Status != "active" {
			return BackupRunDTO{}, ErrBackupRepoNotReady
		}
		backupSetID = strings.TrimSpace(req.BackupSetID)
		backupLabel, err = b.store.AvailableSetLabel(ctx, srv.ID, repo.ID, backupSetID)
		if errors.Is(err, data.ErrBackupSetNotFound) {
			return BackupRunDTO{}, ErrBackupSetNotFound
		}
		if err != nil {
			return BackupRunDTO{}, err
		}
	}
	if action == "backup" {
		if repo.Status != "active" {
			return BackupRunDTO{}, ErrBackupRepoNotReady
		}
		awaitRecon, rErr := b.store.HasNeedsReconciliationBackup(ctx, srv.ID)
		if rErr != nil {
			return BackupRunDTO{}, rErr
		}
		if awaitRecon {
			return BackupRunDTO{}, ErrBackupNeedsReconcile
		}

		backupType = strings.ToLower(strings.TrimSpace(req.BackupType))
		if backupType != pgbackrest.BackupTypeFull && backupType != pgbackrest.BackupTypeDiff {
			return BackupRunDTO{}, &FieldError{Field: "backupType", Message: "Select either 'full' or 'diff' backup type."}
		}
		if backupType == pgbackrest.BackupTypeDiff {
			hasFull, fErr := b.store.HasAvailableFullBackup(ctx, srv.ID, repo.ID)
			if fErr != nil {
				return BackupRunDTO{}, fErr
			}
			if !hasFull {
				return BackupRunDTO{}, ErrFullBackupRequiredFirst
			}
		}
	}

	var repoCfg pgbackrest.RepositoryConfig
	if err := json.Unmarshal([]byte(repo.ConfigJSON), &repoCfg); err != nil {
		return BackupRunDTO{}, err
	}

	now := b.now()
	opKey := strings.TrimSpace(idempotencyKey)
	if opKey == "" {
		opKey = fmt.Sprintf("run_%s_%s_%d", action, backupType, now.UnixNano())
	}
	reqHash := hashBackupRequest(srv.ID, repo.ID, action, backupType+backupSetID)

	payloadBytes, _ := json.Marshal(BackupJobPayload{
		Action:      action,
		BackupType:  backupType,
		BackupLabel: backupLabel,
		Repository:  repoCfg,
	})
	snapBytes, _ := json.Marshal(BackupTargetSnapshot{
		ServerID:         srv.ID,
		ServerName:       srv.Name,
		TargetRevision:   int64(srv.TargetRevision),
		SystemIdentifier: srv.SystemIdentifier,
		RepositoryID:     repo.ID,
		Stanza:           repo.Stanza,
	})

	evtAction := "backup.run_requested"
	evtDetail := fmt.Sprintf("Queued manual %s backup for stanza %q", strings.ToUpper(backupType), repo.Stanza)
	if action == "sync_info" {
		evtAction = "backup.sync_info_requested"
		evtDetail = fmt.Sprintf("Queued pgBackRest repository info synchronization for stanza %q", repo.Stanza)
	}
	if action == "restore_drill" {
		evtAction = "backup.restore_drill_requested"
		evtDetail = fmt.Sprintf("Queued isolated restore drill for backup set %q", backupLabel)
	}

	runRec, _, err := b.store.EnqueueRun(
		ctx,
		data.BackupRunRecord{
			ServerID:           srv.ID,
			RepositoryID:       repo.ID,
			Source:             "manual",
			Action:             action,
			RequestedType:      backupType,
			BackupSetID:        backupSetID,
			RepositorySnapshot: repo.ConfigJSON,
		},
		data.JobRecord{
			ServerID:       srv.ID,
			Kind:           "backup",
			Status:         "queued",
			ActorType:      "admin",
			ActorName:      actor,
			OperationKey:   opKey,
			RequestHash:    reqHash,
			Payload:        string(payloadBytes),
			TargetSnapshot: string(snapBytes),
			AvailableAt:    now,
		},
		false,
		data.AuditEventRecord{
			ServerID:       srv.ID,
			ActorType:      "admin",
			ActorName:      actor,
			Action:         evtAction,
			Outcome:        "succeeded",
			Target:         repo.Stanza,
			TargetSnapshot: string(snapBytes),
			Detail:         evtDetail,
		},
		now,
	)
	if errors.Is(err, data.ErrIdempotencyConflict) {
		return BackupRunDTO{}, ErrIdempotencyConflict
	}
	if err != nil {
		return BackupRunDTO{}, err
	}

	b.notifyServerAgent(srv.ID)
	return toBackupRunDTO(runRec), nil
}

func (b *Backups) RecordRestoreDrill(
	ctx context.Context,
	actor, serverID, setID string,
	req RecordRestoreDrillRequest,
) (RestoreDrillDTO, error) {
	srv, found, err := b.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return RestoreDrillDTO{}, err
	}
	if !found {
		return RestoreDrillDTO{}, ErrServerNotFound
	}

	outcome := strings.ToLower(strings.TrimSpace(req.Outcome))
	if outcome != "succeeded" && outcome != "failed" {
		return RestoreDrillDTO{}, &FieldError{
			Field:   "outcome",
			Message: "Select either 'succeeded' or 'failed' for the restore drill outcome.",
		}
	}
	notes := strings.TrimSpace(req.Notes)
	if notes == "" {
		return RestoreDrillDTO{}, &FieldError{
			Field:   "notes",
			Message: "Record the isolated target instance and sample verification query outcome.",
		}
	}

	now := b.now()
	verifiedAt := now
	if raw := strings.TrimSpace(req.VerifiedAt); raw != "" {
		parsed, pErr := time.Parse(time.RFC3339, raw)
		if pErr != nil {
			if parsedDate, dErr := time.Parse("2006-01-02", raw); dErr == nil {
				parsed = parsedDate.UTC()
			} else {
				return RestoreDrillDTO{}, &FieldError{Field: "verifiedAt", Message: "verifiedAt must be an ISO-8601 date or timestamp."}
			}
		}
		verifiedAt = parsed.UTC()
	}

	saved, err := b.store.RecordRestoreDrill(ctx, data.RestoreDrillRecord{
		ServerID:    srv.ID,
		BackupSetID: strings.TrimSpace(setID),
		VerifiedBy:  actor,
		VerifiedAt:  verifiedAt,
		Outcome:     outcome,
		Notes:       notes,
	}, data.AuditEventRecord{
		ServerID:  srv.ID,
		ActorType: "admin",
		ActorName: actor,
		Action:    "backup.restore_drill_recorded",
		Outcome:   outcome,
		Detail:    fmt.Sprintf("Recorded isolated restore drill (%s): %s", outcome, notes),
	}, now)
	if errors.Is(err, data.ErrBackupSetNotFound) {
		return RestoreDrillDTO{}, ErrBackupSetNotFound
	}
	if err != nil {
		return RestoreDrillDTO{}, err
	}

	return RestoreDrillDTO{
		ID:          saved.ID,
		BackupSetID: saved.BackupSetID,
		VerifiedBy:  saved.VerifiedBy,
		VerifiedAt:  saved.VerifiedAt.Format(time.RFC3339),
		Outcome:     saved.Outcome,
		Notes:       saved.Notes,
	}, nil
}

// ============================================================================
// Agent Pull Protocol Use Cases (/api/v1/agent/*)
// ============================================================================

func (b *Backups) AgentClaimJob(
	ctx context.Context,
	bearerToken string,
	req AgentClaimRequest,
) (*AgentClaimedJobDTO, error) {
	agentRec, err := b.authenticateAgent(ctx, bearerToken, data.AgentPresenceUpdate{
		Hostname:          strings.TrimSpace(req.Hostname),
		PGBackRestVersion: strings.TrimSpace(req.PGBackRestVersion),
		PGDataPath:        strings.TrimSpace(req.PGDataPath),
		SystemIdentifier:  strings.TrimSpace(req.SystemIdentifier),
	})
	if err != nil {
		return nil, err
	}

	waitDur := defaultLongPollWait
	if req.WaitSeconds != nil {
		if *req.WaitSeconds <= 0 {
			waitDur = 0
		} else {
			d := time.Duration(*req.WaitSeconds) * time.Second
			if d > maxLongPollWait {
				d = maxLongPollWait
			}
			waitDur = d
		}
	}

	owner := "agent:" + agentRec.ID
	if agentRec.Hostname != "" {
		owner = fmt.Sprintf("agent:%s@%s", agentRec.ID, agentRec.Hostname)
	}

	// 1. Immediate claim attempt before parking in long-poll wait.
	select {
	case <-b.shutdownCh:
		return nil, nil
	default:
	}
	if claimed, ok, cErr := b.tryClaimForAgent(ctx, agentRec.ServerID, owner); cErr != nil {
		return nil, cErr
	} else if ok {
		return claimed, nil
	}
	if waitDur == 0 {
		return nil, nil
	}

	// 2. Long-poll wait on the server-specific wake channel (zero DB lock held during wait).
	deadline := time.NewTimer(waitDur)
	defer deadline.Stop()

	for {
		wakeCh := b.subscribeServerWake(agentRec.ServerID)
		// Re-check immediately after subscribing to prevent missed wakeups.
		if claimed, ok, cErr := b.tryClaimForAgent(ctx, agentRec.ServerID, owner); cErr != nil {
			return nil, cErr
		} else if ok {
			return claimed, nil
		}

		select {
		case <-b.shutdownCh:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, nil
		case <-wakeCh:
			if claimed, ok, cErr := b.tryClaimForAgent(ctx, agentRec.ServerID, owner); cErr != nil {
				return nil, cErr
			} else if ok {
				return claimed, nil
			}
		}
	}
}

func (b *Backups) tryClaimForAgent(ctx context.Context, serverID, owner string) (*AgentClaimedJobDTO, bool, error) {
	now := b.now()
	runRec, ok, err := b.store.ClaimNextBackupJobForServer(ctx, serverID, owner, agentLeaseTTL, now)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		if enqueued := b.maybeEnqueueReconnectSyncInfo(ctx, serverID, now); enqueued {
			runRec, ok, err = b.store.ClaimNextBackupJobForServer(ctx, serverID, owner, agentLeaseTTL, now)
			if err != nil {
				return nil, false, err
			}
		}
	}
	if !ok {
		return nil, false, nil
	}

	var payload BackupJobPayload
	_ = json.Unmarshal([]byte(runRec.Job.Payload), &payload)
	var targetSnap BackupTargetSnapshot
	_ = json.Unmarshal([]byte(runRec.Job.TargetSnapshot), &targetSnap)

	expStr := ""
	if runRec.Job.LeaseExpiresAt != nil {
		expStr = runRec.Job.LeaseExpiresAt.UTC().Format(time.RFC3339)
	}
	return &AgentClaimedJobDTO{
		JobID:            runRec.JobID,
		RunID:            runRec.ID,
		ServerID:         runRec.ServerID,
		LeaseID:          runRec.Job.LeaseID,
		LeaseExpiresAt:   expStr,
		Action:           payload.Action,
		BackupType:       payload.BackupType,
		BackupLabel:      payload.BackupLabel,
		SystemIdentifier: targetSnap.SystemIdentifier,
		Repository:       payload.Repository,
	}, true, nil
}

func (b *Backups) maybeEnqueueReconnectSyncInfo(ctx context.Context, serverID string, now time.Time) bool {
	awaitRecon, err := b.store.HasNeedsReconciliationBackup(ctx, serverID)
	if err != nil || !awaitRecon {
		return false
	}
	srv, found, err := b.servers.GetActive(ctx, serverID)
	if err != nil || !found {
		return false
	}
	repo, hasRepo, err := b.store.GetActiveRepository(ctx, serverID)
	if err != nil || !hasRepo {
		return false
	}
	var repoCfg pgbackrest.RepositoryConfig
	if err := json.Unmarshal([]byte(repo.ConfigJSON), &repoCfg); err != nil {
		return false
	}
	payloadBytes, _ := json.Marshal(BackupJobPayload{
		Action:     "sync_info",
		Repository: repoCfg,
	})
	snapBytes, _ := json.Marshal(BackupTargetSnapshot{
		ServerID:         srv.ID,
		ServerName:       srv.Name,
		TargetRevision:   int64(srv.TargetRevision),
		SystemIdentifier: srv.SystemIdentifier,
		RepositoryID:     repo.ID,
		Stanza:           repo.Stanza,
	})
	enqueued, err := b.store.EnsureAutoSyncInfoForReconciliation(
		ctx,
		srv.ID,
		repo.ID,
		repo.Stanza,
		repo.ConfigJSON,
		string(payloadBytes),
		string(snapBytes),
		now,
	)
	return err == nil && enqueued
}

func (b *Backups) AgentHeartbeatJob(
	ctx context.Context,
	bearerToken, jobID string,
	req AgentHeartbeatRequest,
) (AgentHeartbeatResponse, error) {
	agentRec, err := b.authenticateAgent(ctx, bearerToken, data.AgentPresenceUpdate{})
	if err != nil {
		return AgentHeartbeatResponse{}, err
	}
	if strings.TrimSpace(req.LeaseID) == "" {
		return AgentHeartbeatResponse{}, &FieldError{Field: "leaseId", Message: "leaseId is required."}
	}

	now := b.now()
	excerpt := pgbackrest.RedactOutput(req.ProgressExcerpt)
	cancelReq, err := b.store.HeartbeatBackupJob(
		ctx, agentRec.ServerID, strings.TrimSpace(jobID), strings.TrimSpace(req.LeaseID),
		excerpt, agentLeaseTTL, now,
	)
	if errors.Is(err, data.ErrJobLeaseLost) {
		return AgentHeartbeatResponse{}, ErrBackupLeaseConflict
	}
	if err != nil {
		return AgentHeartbeatResponse{}, err
	}

	return AgentHeartbeatResponse{
		CancelRequested: cancelReq,
		LeaseExpiresAt:  now.Add(agentLeaseTTL).Format(time.RFC3339),
	}, nil
}

func (b *Backups) AgentCompleteJob(
	ctx context.Context,
	bearerToken, jobID string,
	req AgentCompleteRequest,
) (BackupRunDTO, error) {
	agentRec, err := b.authenticateAgent(ctx, bearerToken, data.AgentPresenceUpdate{})
	if err != nil {
		return BackupRunDTO{}, err
	}
	if strings.TrimSpace(req.LeaseID) == "" {
		return BackupRunDTO{}, &FieldError{Field: "leaseId", Message: "leaseId is required."}
	}

	var observed []data.ObservedSetInput
	hasSnapshot := req.Snapshot != nil
	if req.Snapshot != nil {
		observed = make([]data.ObservedSetInput, 0, len(req.Snapshot.Backups))
		for _, item := range req.Snapshot.Backups {
			observed = append(observed, data.ObservedSetInput{
				Label:         item.Label,
				BackupType:    item.BackupType,
				ParentLabel:   item.ParentLabel,
				StartedAtMs:   item.StartedAtMs,
				StoppedAtMs:   item.StoppedAtMs,
				SizeBytes:     item.SizeBytes,
				RepoSizeBytes: item.RepoSizeBytes,
				ArchiveStart:  item.ArchiveStart,
				ArchiveStop:   item.ArchiveStop,
				Error:         item.Error,
			})
		}
	}

	resMeta, _ := json.Marshal(map[string]any{
		"failedStage":   strings.TrimSpace(req.FailedStage),
		"walArchiveOk":  req.WALArchiveOK,
		"producedLabel": strings.TrimSpace(req.ProducedLabel),
	})

	completed, err := b.store.CompleteBackupJob(ctx, data.CompleteBackupJobParams{
		ServerID:       agentRec.ServerID,
		JobID:          strings.TrimSpace(jobID),
		LeaseID:        strings.TrimSpace(req.LeaseID),
		CommandOK:      req.CommandOK,
		WALArchiveOK:   req.WALArchiveOK,
		ErrorCode:      strings.TrimSpace(req.ErrorCode),
		ErrorSummary:   pgbackrest.RedactOutput(req.ErrorSummary),
		LogExcerpt:     pgbackrest.RedactOutput(req.LogExcerpt),
		ResultJSON:     string(resMeta),
		HasSnapshot:    hasSnapshot,
		SnapshotSets:   observed,
		ProducedLabel:  strings.TrimSpace(req.ProducedLabel),
		CancelledByReq: req.Cancelled,
		Now:            b.now(),
	})
	if errors.Is(err, data.ErrJobLeaseLost) {
		return BackupRunDTO{}, ErrBackupLeaseConflict
	}
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return BackupRunDTO{}, ErrJobNotFound
		}
		return BackupRunDTO{}, err
	}

	// If another backup job is queued on this server, wake any waiting long-poll immediately.
	b.notifyServerAgent(agentRec.ServerID)
	return toBackupRunDTO(completed), nil
}

func (b *Backups) authenticateAgent(
	ctx context.Context,
	rawToken string,
	presence data.AgentPresenceUpdate,
) (data.BackupAgentRecord, error) {
	trimmed := strings.TrimSpace(rawToken)
	if !strings.HasPrefix(trimmed, "pga_") || len(trimmed) < 16 {
		return data.BackupAgentRecord{}, ErrAgentUnauthorized
	}
	rec, err := b.store.AuthenticateAndTouchAgent(ctx, hashAgentToken(trimmed), presence, b.now())
	if errors.Is(err, data.ErrAgentUnauthorized) {
		return data.BackupAgentRecord{}, ErrAgentUnauthorized
	}
	if err != nil {
		return data.BackupAgentRecord{}, err
	}
	return rec, nil
}

// ============================================================================
// Background Control-Plane Scheduler & Lease Monitor
// ============================================================================

// StartScheduler recovers any overdue schedules from downtime (recording a missed-window audit
// summary without thundering-herd catch-up), expires stale backup leases into needs_reconciliation,
// and triggers due schedules in the background until ctx is cancelled.
func (b *Backups) StartScheduler(ctx context.Context) error {
	if err := b.recoverMissedWindowsOnStartup(ctx); err != nil {
		return err
	}
	if _, err := b.store.ExpireStaleBackupLeases(ctx, b.now()); err != nil {
		return err
	}

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		ticker := time.NewTicker(schedulerTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				b.Shutdown()
				return
			case <-b.shutdownCh:
				return
			case <-ticker.C:
				b.RunSchedulerStep(ctx)
			case <-b.schedWake:
				b.RunSchedulerStep(ctx)
			}
		}
	}()
	return nil
}

func (b *Backups) recoverMissedWindowsOnStartup(ctx context.Context) error {
	now := b.now()
	// Any schedule more than 2 minutes behind at process startup was missed during downtime.
	cutoff := now.Add(-2 * time.Minute)
	dueSlots, err := b.store.ListDueSchedules(ctx, cutoff)
	if err != nil {
		return err
	}
	for _, slot := range dueSlots {
		nextAt, nErr := pgbackrest.NextRunAt(pgbackrest.ScheduleSpec{
			WeekDays:  slot.Schedule.WeekDays,
			LocalTime: slot.Schedule.LocalTime,
			Timezone:  slot.Schedule.Timezone,
		}, now)
		if nErr != nil {
			continue
		}
		detail := fmt.Sprintf(
			"Skipped missed %s backup window (%s) after control-plane downtime; next scheduled run is %s",
			slot.Schedule.BackupType,
			slot.DueAt.Format(time.RFC3339),
			nextAt.Format(time.RFC3339),
		)
		if err := b.store.AdvanceScheduleMissedWindow(ctx, slot.Schedule.ID, slot.DueAt, nextAt, data.AuditEventRecord{
			ServerID:  slot.Schedule.ServerID,
			ActorType: "scheduler",
			ActorName: "scheduler",
			Action:    "backup.schedule_missed_downtime",
			Outcome:   "succeeded",
			Target:    slot.Repository.Stanza,
			Detail:    detail,
		}, now); err != nil {
			slog.Warn("advance missed backup schedule window failed", "schedule_id", slot.Schedule.ID, "error", err)
		}
	}
	return nil
}

func (b *Backups) RunSchedulerStep(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := b.now()
	if _, err := b.store.ExpireStaleBackupLeases(ctx, now); err != nil {
		if ctx.Err() != nil {
			return
		}
		slog.Warn("expire stale backup leases failed", "error", err)
	}
	if ctx.Err() != nil {
		return
	}

	dueSlots, err := b.store.ListDueSchedules(ctx, now)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		slog.Warn("list due backup schedules failed", "error", err)
		return
	}

	for _, slot := range dueSlots {
		// Compute next run strictly after max(slot.DueAt, now) so a schedule triggers at most once per slot.
		ref := now
		if slot.DueAt.After(ref) {
			ref = slot.DueAt
		}
		nextAt, nErr := pgbackrest.NextRunAt(pgbackrest.ScheduleSpec{
			WeekDays:  slot.Schedule.WeekDays,
			LocalTime: slot.Schedule.LocalTime,
			Timezone:  slot.Schedule.Timezone,
		}, ref)
		if nErr != nil {
			slog.Warn("compute next schedule run failed", "schedule_id", slot.Schedule.ID, "error", nErr)
			continue
		}

		srv, found, sErr := b.servers.GetActive(ctx, slot.Schedule.ServerID)
		if sErr != nil || !found {
			continue
		}

		var repoCfg pgbackrest.RepositoryConfig
		_ = json.Unmarshal([]byte(slot.Repository.ConfigJSON), &repoCfg)
		payloadBytes, _ := json.Marshal(BackupJobPayload{
			Action:     "backup",
			BackupType: slot.Schedule.BackupType,
			Repository: repoCfg,
		})
		snapBytes, _ := json.Marshal(BackupTargetSnapshot{
			ServerID:         srv.ID,
			ServerName:       srv.Name,
			TargetRevision:   int64(srv.TargetRevision),
			SystemIdentifier: srv.SystemIdentifier,
			RepositoryID:     slot.Repository.ID,
			Stanza:           slot.Repository.Stanza,
		})

		queued, _, tErr := b.store.TriggerScheduledSlot(
			ctx, slot, nextAt, string(payloadBytes), string(snapBytes), now,
		)
		if tErr != nil {
			slog.Warn("trigger scheduled backup slot failed", "schedule_id", slot.Schedule.ID, "error", tErr)
			continue
		}
		if queued {
			b.notifyServerAgent(srv.ID)
		}
	}
}

// ============================================================================
// Conversion & Restore Guide Builders
// ============================================================================

func toAgentStatusDTO(rec data.BackupAgentRecord, configured bool, serverSysID string, now time.Time) BackupAgentStatusDTO {
	if !configured {
		return BackupAgentStatusDTO{Configured: false, Online: false}
	}
	dto := BackupAgentStatusDTO{
		Configured:        true,
		TokenPrefix:       rec.TokenPrefix,
		Hostname:          rec.Hostname,
		PGBackRestVersion: rec.PGBackRestVersion,
		PGDataPath:        rec.PGDataPath,
		SystemIdentifier:  rec.SystemIdentifier,
		RotatedAt:         rec.RotatedAt.Format(time.RFC3339),
	}
	if rec.LastSeenAt != nil {
		dto.LastSeenAt = rec.LastSeenAt.Format(time.RFC3339)
		if now.Sub(*rec.LastSeenAt) <= agentOnlineThreshold {
			dto.Online = true
		}
	}
	if serverSysID != "" && rec.SystemIdentifier != "" {
		matched := serverSysID == rec.SystemIdentifier
		dto.IdentityMatch = &matched
	}
	return dto
}

func toRepositoryDTO(rec data.BackupRepositoryRecord, agentOnline bool) BackupRepositoryDTO {
	var cfg pgbackrest.RepositoryConfig
	_ = json.Unmarshal([]byte(rec.ConfigJSON), &cfg)
	dto := BackupRepositoryDTO{
		ID:            rec.ID,
		ServerID:      rec.ServerID,
		Stanza:        rec.Stanza,
		RepoNumber:    rec.RepoNumber,
		Kind:          rec.Kind,
		Config:        cfg,
		CredentialRef: rec.CredentialRef,
		RetentionFull: rec.RetentionFull,
		WALArchiveOK:  rec.WALArchiveOK,
		Status:        rec.Status,
		LastError:     rec.LastError,
		IsCachedView:  !agentOnline && rec.LastInfoAt != nil,
		UpdatedAt:     rec.UpdatedAt.Format(time.RFC3339),
	}
	if rec.VerifiedAt != nil {
		dto.VerifiedAt = rec.VerifiedAt.Format(time.RFC3339)
	}
	if rec.LastInfoAt != nil {
		dto.LastInfoAt = rec.LastInfoAt.Format(time.RFC3339)
	}
	if rec.RetiredAt != nil {
		dto.RetiredAt = rec.RetiredAt.Format(time.RFC3339)
	}
	return dto
}

func toScheduleDTO(rec data.BackupScheduleRecord) BackupScheduleDTO {
	dto := BackupScheduleDTO{
		ID:         rec.ID,
		BackupType: rec.BackupType,
		WeekDays:   rec.WeekDays,
		LocalTime:  rec.LocalTime,
		Timezone:   rec.Timezone,
		Enabled:    rec.Enabled,
		UpdatedAt:  rec.UpdatedAt.Format(time.RFC3339),
	}
	if dto.WeekDays == nil {
		dto.WeekDays = []int{}
	}
	if rec.NextRunAt != nil {
		dto.NextRunAt = rec.NextRunAt.Format(time.RFC3339)
	}
	if rec.LastTriggeredFor != nil {
		dto.LastTriggeredFor = rec.LastTriggeredFor.Format(time.RFC3339)
	}
	return dto
}

func toBackupSetDTO(rec data.BackupSetRecord, cfg pgbackrest.RepositoryConfig) BackupSetDTO {
	dto := BackupSetDTO{
		ID:            rec.ID,
		RepositoryID:  rec.RepositoryID,
		Label:         rec.Label,
		BackupType:    rec.BackupType,
		ParentLabel:   rec.ParentLabel,
		StartedAt:     rec.StartedAt.Format(time.RFC3339),
		SizeBytes:     rec.SizeBytes,
		RepoSizeBytes: rec.RepoSizeBytes,
		ArchiveStart:  rec.ArchiveStart,
		ArchiveStop:   rec.ArchiveStop,
		Availability:  rec.Availability,
		ObservedAt:    rec.ObservedAt.Format(time.RFC3339),
		RestoreGuide:  buildRestoreGuide(rec, cfg),
	}
	if rec.StoppedAt != nil {
		dto.StoppedAt = rec.StoppedAt.Format(time.RFC3339)
	}
	if rec.LatestDrill != nil {
		dto.LatestDrill = &RestoreDrillDTO{
			ID:          rec.LatestDrill.ID,
			BackupSetID: rec.LatestDrill.BackupSetID,
			VerifiedBy:  rec.LatestDrill.VerifiedBy,
			VerifiedAt:  rec.LatestDrill.VerifiedAt.Format(time.RFC3339),
			Outcome:     rec.LatestDrill.Outcome,
			Notes:       rec.LatestDrill.Notes,
		}
	}
	return dto
}

func toBackupRunDTO(rec data.BackupRunRecord) BackupRunDTO {
	dto := BackupRunDTO{
		ID:                 rec.ID,
		JobID:              rec.JobID,
		ServerID:           rec.ServerID,
		RepositoryID:       rec.RepositoryID,
		Source:             rec.Source,
		Action:             rec.Action,
		RequestedType:      rec.RequestedType,
		ActualType:         rec.ActualType,
		BackupSetID:        rec.BackupSetID,
		BackupSetLabel:     rec.BackupSetLabel,
		Status:             rec.Job.Status,
		LogExcerpt:         rec.LogExcerpt,
		SkipReason:         rec.SkipReason,
		ErrorCode:          rec.Job.ErrorCode,
		ErrorMessage:       rec.Job.ErrorSummary,
		DurationMs:         rec.Job.DurationMs,
		ReconciledBy:       rec.Job.ReconciledBy,
		ReconciliationNote: rec.Job.ReconciliationNote,
		CreatedAt:          rec.CreatedAt.Format(time.RFC3339),
	}
	if rec.ScheduledFor != nil {
		dto.ScheduledFor = rec.ScheduledFor.Format(time.RFC3339)
	}
	if rec.Job.ClaimedAt != nil {
		dto.ClaimedAt = rec.Job.ClaimedAt.Format(time.RFC3339)
	}
	if rec.Job.FinishedAt != nil {
		dto.FinishedAt = rec.Job.FinishedAt.Format(time.RFC3339)
	}
	if rec.Job.ReconciledAt != nil {
		dto.ReconciledAt = rec.Job.ReconciledAt.Format(time.RFC3339)
	}
	return dto
}

func buildRestoreGuide(set data.BackupSetRecord, cfg pgbackrest.RepositoryConfig) RestoreGuideDTO {
	stanza := cfg.Stanza
	if stanza == "" {
		stanza = "main"
	}
	repoSummary := fmt.Sprintf("Disk %s", cfg.RepoPath)
	repoFlags := fmt.Sprintf("--repo1-type=posix --repo1-path=%s", cfg.RepoPath)
	if cfg.Kind == pgbackrest.RepoKindS3 {
		repoSummary = fmt.Sprintf("s3://%s%s (%s)", cfg.S3Bucket, cfg.S3PathPrefix, cfg.S3Region)
		repoFlags = fmt.Sprintf(
			"--repo1-type=s3 --repo1-s3-bucket=%s --repo1-s3-region=%s --repo1-path=%s",
			cfg.S3Bucket, cfg.S3Region, cfg.S3PathPrefix,
		)
		if cfg.S3Endpoint != "" {
			repoFlags += fmt.Sprintf(" --repo1-s3-endpoint=%s --repo1-s3-uri-style=%s", cfg.S3Endpoint, cfg.S3URIStyle)
		}
	}

	targetDir := "/var/lib/postgresql/restore-drill/data"
	cmd := strings.Join([]string{
		"# 1. Prepare empty 0700 PGDATA on an isolated host (NEVER overwrite live production PGDATA)",
		fmt.Sprintf("install -d -m 0700 -o postgres -g postgres %s", targetDir),
		"",
		"# 2. Restore selected backup set and replay required WAL segments",
		fmt.Sprintf(
			"sudo -u postgres pgbackrest --stanza=%s %s \\\n  --pg1-path=%s --set=%s --type=immediate --target-action=promote restore",
			stanza, repoFlags, targetDir, set.Label,
		),
		"",
		"# 3. Start isolated PostgreSQL instance on a non-production port with archive_mode=off",
		fmt.Sprintf("sudo -u postgres pg_ctl -D %s -o \"-p 55432 -c archive_mode=off\" start", targetDir),
		"psql -h 127.0.0.1 -p 55432 -U postgres -c \"SELECT pg_is_in_recovery(), now();\"",
	}, "\n")

	return RestoreGuideDTO{
		BackupLabel:       set.Label,
		Stanza:            stanza,
		RepositorySummary: repoSummary,
		PGCompatibility:   "Use the exact same PostgreSQL major version and CPU architecture as the source cluster.",
		Steps: []string{
			"Provision an isolated drill host or container matching the source PostgreSQL major version.",
			"Mount or grant read-only access to the pgBackRest repository and WAL archive.",
			"Run pgbackrest restore with --set=" + set.Label + " into an empty 0700 data directory.",
			"Start the restored instance with archive_mode=off so it never pushes WAL into production.",
			"Run sample business SQL verification queries and record the drill outcome in PGOne.",
		},
		CommandSnippet: cmd,
	}
}

func buildArchiveSnippet(stanza string) string {
	if strings.TrimSpace(stanza) == "" {
		stanza = "main"
	}
	return strings.Join([]string{
		"wal_level = replica",
		"archive_mode = on",
		fmt.Sprintf("archive_command = 'pgbackrest --config=/var/lib/pg-one-agent/pgbackrest.conf --stanza=%s archive-push %%p'", stanza),
	}, "\n")
}

func sanitizeDefaultStanza(serverName string) string {
	lower := strings.ToLower(strings.TrimSpace(serverName))
	var b strings.Builder
	lastDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "pg-main"
	}
	if len(res) > 48 {
		res = res[:48]
	}
	return res
}

func hashAgentToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

func hashBackupRequest(serverID, repoID, action, backupType string) string {
	raw := fmt.Sprintf("%s|%s|%s|%s", serverID, repoID, action, backupType)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func mapRepoValidationErr(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "stanza"):
		return &FieldError{Field: "stanza", Message: msg}
	case strings.Contains(msg, "repoPath"):
		return &FieldError{Field: "repoPath", Message: msg}
	case strings.Contains(msg, "s3Bucket"):
		return &FieldError{Field: "s3Bucket", Message: msg}
	case strings.Contains(msg, "s3Region"):
		return &FieldError{Field: "s3Region", Message: msg}
	case strings.Contains(msg, "s3Endpoint"):
		return &FieldError{Field: "s3Endpoint", Message: msg}
	case strings.Contains(msg, "s3PathPrefix"):
		return &FieldError{Field: "s3PathPrefix", Message: msg}
	case strings.Contains(msg, "s3KeyEnv"), strings.Contains(msg, "s3SecretEnv"), strings.Contains(msg, "s3AuthMode"):
		return &FieldError{Field: "s3AuthMode", Message: msg}
	case strings.Contains(msg, "retentionFull"):
		return &FieldError{Field: "retentionFull", Message: msg}
	default:
		return &FieldError{Field: "kind", Message: msg}
	}
}
