package integration_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/infra/pgbackrest"
)

func agentRequestJSON(
	t *testing.T,
	ts *TestServer,
	token, path string,
	payload any,
) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal agent payload: %v", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.Server.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Note: deliberately do NOT set browser Origin header to verify /api/v1/agent/* works from non-browser CLI agents!
	resp, err := ts.Client.Do(req)
	if err != nil {
		t.Fatalf("agent POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, respBody
}

func writeFakePGData(t *testing.T, systemIdentifier string) string {
	t.Helper()
	pgData := filepath.Join(t.TempDir(), "pgdata")
	if err := os.MkdirAll(filepath.Join(pgData, "global"), 0o700); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if sysUint, err := strconv.ParseUint(strings.TrimSpace(systemIdentifier), 10, 64); err == nil && sysUint > 0 {
		binary.LittleEndian.PutUint64(buf[:8], sysUint)
	} else {
		binary.LittleEndian.PutUint64(buf[:8], 7100200300400500600)
	}
	if err := os.WriteFile(filepath.Join(pgData, "global", "pg_control"), buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return pgData
}

// buildFakePGBackRestExecutable copies the shared POSIX python3 pgBackRest simulator into stateDir
// so state files, FAIL_STAGE, and BACKUP_SLEEP_SEC resolve inside stateDir automatically.
func buildFakePGBackRestExecutable(t *testing.T, stateDir string) string {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("testdata/fake-pgbackrest.py")
	if err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(stateDir, "fake-pgbackrest")
	if err := os.WriteFile(binPath, script, 0o755); err != nil {
		t.Fatal(err)
	}
	return binPath
}

func waitForBackupRunTerminal(
	t *testing.T,
	ts *TestServer,
	cookie *http.Cookie,
	serverID, runID string,
	timeout time.Duration,
) biz.BackupOverviewDTO {
	t.Helper()
	if strings.TrimSpace(runID) == "" {
		t.Fatal("waitForBackupRunTerminal called with empty runID")
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, body := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", serverID), nil, cookie)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET backup overview = %d: %s", resp.StatusCode, string(body))
		}
		var ov biz.BackupOverviewDTO
		if err := json.Unmarshal(body, &ov); err != nil {
			t.Fatal(err)
		}
		for _, r := range ov.Runs {
			if r.ID == runID && r.Status != "queued" && r.Status != "running" {
				return ov
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for backup run %s to finish", runID)
	return biz.BackupOverviewDTO{}
}

func TestBackupsAgentPullEndToEndLifecycleIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	sessionCookie := bootstrapSignedInAdmin(t, ts)

	// Register two distinct servers to verify strict per-server agent token isolation.
	srvA := registerTestServer(t, ts, pg, sessionCookie, "Prod Backup Primary", false)
	srvB := registerTestServer(t, ts, pg, sessionCookie, "Analytics Secondary", false)

	sysID := ""
	if srvA.Probe != nil {
		sysID = srvA.Probe.SystemIdentifier
	}
	pgDataDir := writeFakePGData(t, sysID)
	fakeStateDir := filepath.Join(t.TempDir(), "fake-pgbackrest-state")
	fakeBin := buildFakePGBackRestExecutable(t, fakeStateDir)

	// 1. Issue agent token on Server A, then rotate it and verify the old token is immediately rejected with 401.
	resp, body := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/agent-token", srvA.ID), nil, sessionCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issue token 1 = %d: %s", resp.StatusCode, string(body))
	}
	var firstTok biz.IssueAgentTokenResponse
	_ = json.Unmarshal(body, &firstTok)
	if !strings.HasPrefix(firstTok.Token, "pga_") {
		t.Fatalf("expected pga_ token, got %q", firstTok.Token)
	}

	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/agent-token", srvA.ID), nil, sessionCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate token = %d: %s", resp.StatusCode, string(body))
	}
	var rotatedTok biz.IssueAgentTokenResponse
	_ = json.Unmarshal(body, &rotatedTok)
	if rotatedTok.Token == firstTok.Token {
		t.Fatalf("expected rotated token to differ from first token")
	}

	oldClaimResp, _ := agentRequestJSON(t, ts, firstTok.Token, "/api/v1/agent/jobs/claim", map[string]any{"waitSeconds": 0})
	if oldClaimResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked token to return 401, got %d", oldClaimResp.StatusCode)
	}

	// Also issue an agent token for Server B to verify cross-server isolation.
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/agent-token", srvB.ID), nil, sessionCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issue token B = %d: %s", resp.StatusCode, string(body))
	}
	var tokB biz.IssueAgentTokenResponse
	_ = json.Unmarshal(body, &tokB)

	// 2. Start real `pgbackrest.Agent` background loop for Server A!
	agentWorkDir := filepath.Join(t.TempDir(), "agent-work")
	s3Env := map[string]string{
		"AWS_ACCESS_KEY_ID":     "AKIAEXAMPLEKEY123456",
		"AWS_SECRET_ACCESS_KEY": "TOPSECRET123_AWS_SECRET_KEY",
	}
	agentA, err := pgbackrest.NewAgent(pgbackrest.AgentConfig{
		ServerURL:         ts.Server.URL,
		Token:             rotatedTok.Token,
		WorkDir:           agentWorkDir,
		PGDataPath:        pgDataDir,
		PGPort:            pg.Port,
		PGUser:            pg.AdminUser,
		BinaryPath:        fakeBin,
		PollWaitSeconds:   5,
		HeartbeatInterval: 100 * time.Millisecond,
		HTTPClient:        ts.Client,
		EnvLookup:         func(k string) string { return s3Env[k] },
	})
	if err != nil {
		t.Fatalf("NewAgent failed: %v", err)
	}
	agentCtx, stopAgentA := context.WithCancel(context.Background())
	var agentExited atomic.Bool
	go func() {
		_ = agentA.Run(agentCtx)
		agentExited.Store(true)
	}()
	t.Cleanup(func() {
		stopAgentA()
	})

	// Wait briefly for agent's initial long-poll request to mark Server A's agent as online.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, b := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srvA.ID), nil, sessionCookie)
		if r.StatusCode == http.StatusOK {
			var ov biz.BackupOverviewDTO
			_ = json.Unmarshal(b, &ov)
			if ov.Agent.Online && ov.Agent.PGBackRestVersion == "2.53.1" {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 3. Configure Disk Repository (retention=2) & verify failure diagnostics first (WAL archive failure).
	diskRepoDir := filepath.Join(t.TempDir(), "disk-repo1")
	resp, body = ts.RequestJSON(http.MethodPut, fmt.Sprintf("/api/v1/servers/%s/backup/repository", srvA.ID), biz.SaveRepositoryRequest{
		Stanza:        "prod-primary",
		Kind:          "disk",
		RetentionFull: 2,
		RepoPath:      diskRepoDir,
	}, sessionCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT disk repository = %d: %s", resp.StatusCode, string(body))
	}

	// Inject WAL archive check failure -> repository transitions to check_failed with clear stage diagnosis.
	_ = os.WriteFile(filepath.Join(fakeStateDir, "FAIL_STAGE"), []byte("archive_check"), 0o600)
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/repository/verify", srvA.ID), nil, sessionCookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST verify (expected fail) = %d: %s", resp.StatusCode, string(body))
	}
	var failVerifyRun biz.BackupRunDTO
	_ = json.Unmarshal(body, &failVerifyRun)
	ovAfterFail := waitForBackupRunTerminal(t, ts, sessionCookie, srvA.ID, failVerifyRun.ID, 5*time.Second)
	if ovAfterFail.Repository == nil || ovAfterFail.Repository.Status != "check_failed" {
		t.Fatalf("expected repository status check_failed, got %+v", ovAfterFail.Repository)
	}
	if !strings.Contains(ovAfterFail.Repository.LastError, "archive_check") {
		t.Fatalf("expected WAL archive check error detail, got %q", ovAfterFail.Repository.LastError)
	}

	// Clear failure -> re-verify -> instant long-poll wakeup (<1s) transitions repository to active!
	_ = os.Remove(filepath.Join(fakeStateDir, "FAIL_STAGE"))
	startVerify := time.Now()
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/repository/verify", srvA.ID), nil, sessionCookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST verify = %d: %s", resp.StatusCode, string(body))
	}
	var okVerifyRun biz.BackupRunDTO
	_ = json.Unmarshal(body, &okVerifyRun)
	ovActive := waitForBackupRunTerminal(t, ts, sessionCookie, srvA.ID, okVerifyRun.ID, 5*time.Second)
	if time.Since(startVerify) > 2*time.Second {
		t.Fatalf("expected long-poll wakeup under 2s, took %s", time.Since(startVerify))
	}
	if ovActive.Repository == nil || ovActive.Repository.Status != "active" || !ovActive.Repository.WALArchiveOK {
		t.Fatalf("expected active repository with WALArchiveOK=true (okVerifyRun=%+v, runs=%+v), got %+v", okVerifyRun, ovActive.Runs, ovActive.Repository)
	}

	// Server B's agent token must NOT be able to see or touch Server A's jobs.
	crossHB, _ := agentRequestJSON(t, ts, tokB.Token, fmt.Sprintf("/api/v1/agent/jobs/%s/heartbeat", okVerifyRun.JobID), map[string]any{
		"leaseId": "lse_fake",
	})
	if crossHB.StatusCode != http.StatusConflict {
		t.Fatalf("expected cross-server heartbeat to fail with 409 lease_conflict, got %d", crossHB.StatusCode)
	}

	// 4. Attempting Differential backup BEFORE any Full backup exists must return 409 full_backup_required.
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srvA.ID), biz.TriggerBackupRunRequest{
		Action:     "backup",
		BackupType: "diff",
	}, sessionCookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 when diff requested before first full, got %d: %s", resp.StatusCode, string(body))
	}

	// 5. Run Full #1 (with Idempotency-Key verification), Diff #1, Full #2, Full #3 -> verify retention=2 expires Full #1 & Diff #1!
	triggerAndWait := func(btype, idemp string) biz.BackupOverviewDTO {
		headers := map[string]string{}
		if idemp != "" {
			headers["Idempotency-Key"] = idemp
		}
		r, b := requestJSONWithHeaders(t, ts, http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srvA.ID), biz.TriggerBackupRunRequest{
			Action:     "backup",
			BackupType: btype,
		}, sessionCookie, headers)
		if r.StatusCode != http.StatusAccepted {
			t.Fatalf("trigger %s = %d: %s", btype, r.StatusCode, string(b))
		}
		var runDTO biz.BackupRunDTO
		_ = json.Unmarshal(b, &runDTO)

		if idemp != "" {
			// Duplicate request with identical Idempotency-Key returns same JobID; different payload returns 409.
			rDup, bDup := requestJSONWithHeaders(t, ts, http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srvA.ID), biz.TriggerBackupRunRequest{
				Action:     "backup",
				BackupType: btype,
			}, sessionCookie, headers)
			if rDup.StatusCode != http.StatusAccepted {
				t.Fatalf("idempotent duplicate = %d: %s", rDup.StatusCode, string(bDup))
			}
			var dupDTO biz.BackupRunDTO
			_ = json.Unmarshal(bDup, &dupDTO)
			if dupDTO.JobID != runDTO.JobID {
				t.Fatalf("expected idempotent jobId %s, got %s", runDTO.JobID, dupDTO.JobID)
			}

			rConflict, _ := requestJSONWithHeaders(t, ts, http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srvA.ID), biz.TriggerBackupRunRequest{
				Action:     "sync_info",
			}, sessionCookie, headers)
			if rConflict.StatusCode != http.StatusConflict {
				t.Fatalf("expected 409 idempotency_conflict on mismatched payload, got %d", rConflict.StatusCode)
			}
		}

		return waitForBackupRunTerminal(t, ts, sessionCookie, srvA.ID, runDTO.ID, 5*time.Second)
	}

	ov1 := triggerAndWait("full", "manual-full-1")
	if len(ov1.Sets) != 1 || ov1.Sets[0].BackupType != "full" || ov1.Sets[0].Availability != "available" {
		t.Fatalf("expected 1 available full set after Full #1, got %+v", ov1.Sets)
	}
	firstFullLabel := ov1.Sets[0].Label

	ov2 := triggerAndWait("diff", "")
	if len(ov2.Sets) != 2 {
		t.Fatalf("expected 2 sets after Diff #1, got %d", len(ov2.Sets))
	}

	_ = triggerAndWait("full", "")
	ov4 := triggerAndWait("full", "") // 3rd Full with retention-full=2 -> Full #1 and Diff #1 become 'expired'

	availCount, expiredCount := 0, 0
	for _, s := range ov4.Sets {
		switch s.Availability {
		case "available":
			availCount++
		case "expired":
			expiredCount++
			if s.Label != firstFullLabel && s.ParentLabel != firstFullLabel {
				t.Fatalf("unexpected set marked expired: %+v", s)
			}
		}
	}
	if availCount != 2 || expiredCount != 2 {
		t.Fatalf("expected 2 available fulls and 2 expired sets after retention=2 prune, got avail=%d expired=%d", availCount, expiredCount)
	}

	// 6. Live backup cancellation via heartbeat cancelRequested signal!
	_ = os.WriteFile(filepath.Join(fakeStateDir, "BACKUP_SLEEP_SEC"), []byte("10"), 0o600)
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srvA.ID), biz.TriggerBackupRunRequest{
		Action:     "backup",
		BackupType: "diff",
	}, sessionCookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger slow diff = %d: %s", resp.StatusCode, string(body))
	}
	var slowRun biz.BackupRunDTO
	_ = json.Unmarshal(body, &slowRun)

	// Wait until agent claims it (status == 'running'), then send Cancel via /jobs/:jobId/cancel.
	for i := 0; i < 60; i++ {
		jr, jb := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/jobs/%s", srvA.ID, slowRun.JobID), nil, sessionCookie)
		if jr.StatusCode == http.StatusOK {
			var jdto biz.JobDTO
			_ = json.Unmarshal(jb, &jdto)
			if jdto.Status == "running" {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	cancelResp, cancelBody := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/jobs/%s/cancel", srvA.ID, slowRun.JobID), nil, sessionCookie)
	if cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("POST cancel backup job = %d: %s", cancelResp.StatusCode, string(cancelBody))
	}
	ovCancelled := waitForBackupRunTerminal(t, ts, sessionCookie, srvA.ID, slowRun.ID, 5*time.Second)
	_ = os.Remove(filepath.Join(fakeStateDir, "BACKUP_SLEEP_SEC"))

	foundCancelled := false
	for _, r := range ovCancelled.Runs {
		if r.ID == slowRun.ID && r.Status == "cancelled" {
			foundCancelled = true
		}
	}
	if !foundCancelled {
		t.Fatalf("expected slow backup run %s to finish as cancelled", slowRun.ID)
	}

	// 7. Switch repository from Disk to S3 -> historical Disk repository & sets remain preserved,
	//    S3 repository verifies with S3 env credentials, runs a scheduled Diff backup, and records an isolated Restore Drill!
	resp, body = ts.RequestJSON(http.MethodPut, fmt.Sprintf("/api/v1/servers/%s/backup/repository", srvA.ID), biz.SaveRepositoryRequest{
		Stanza:        "prod-primary",
		Kind:          "s3",
		RetentionFull: 2,
		S3Bucket:      "pgone-integration-backups",
		S3Region:      "us-east-1",
		S3Endpoint:    "s3.us-east-1.amazonaws.com",
		S3PathPrefix:  "/clusters/prod-primary",
		S3AuthMode:    "env",
		S3KeyEnv:      "AWS_ACCESS_KEY_ID",
		S3SecretEnv:   "AWS_SECRET_ACCESS_KEY",
	}, sessionCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT s3 repository = %d: %s", resp.StatusCode, string(body))
	}

	// Verify S3 secret redaction if stanza-create fails with leaked secret in stderr!
	_ = os.WriteFile(filepath.Join(fakeStateDir, "FAIL_STAGE"), []byte("stanza_create"), 0o600)
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/repository/verify", srvA.ID), nil, sessionCookie)
	var s3FailVerify biz.BackupRunDTO
	_ = json.Unmarshal(body, &s3FailVerify)
	ovS3Fail := waitForBackupRunTerminal(t, ts, sessionCookie, srvA.ID, s3FailVerify.ID, 5*time.Second)
	if strings.Contains(ovS3Fail.Repository.LastError, "TOPSECRET123") {
		t.Fatalf("S3 secret leaked in repository error: %s", ovS3Fail.Repository.LastError)
	}
	_ = os.Remove(filepath.Join(fakeStateDir, "FAIL_STAGE"))

	// Verify S3 repository cleanly and run Full backup on S3.
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/repository/verify", srvA.ID), nil, sessionCookie)
	var s3OkVerify biz.BackupRunDTO
	_ = json.Unmarshal(body, &s3OkVerify)
	_ = waitForBackupRunTerminal(t, ts, sessionCookie, srvA.ID, s3OkVerify.ID, 5*time.Second)

	ovS3Full := triggerAndWait("full", "")
	if len(ovS3Full.RetiredRepositories) != 1 || ovS3Full.RetiredRepositories[0].Kind != "disk" {
		t.Fatalf("expected retired disk repository to be preserved, got %+v", ovS3Full.RetiredRepositories)
	}

	// Find the new S3 backup set and record an isolated restore drill.
	var s3SetID string
	for _, s := range ovS3Full.Sets {
		if s.RepositoryID == ovS3Full.Repository.ID && s.Availability == "available" {
			s3SetID = s.ID
			if !strings.Contains(s.RestoreGuide.CommandSnippet, "--repo1-type=s3") {
				t.Fatalf("expected S3 restore guide command snippet, got:\n%s", s.RestoreGuide.CommandSnippet)
			}
			break
		}
	}
	if s3SetID == "" {
		t.Fatalf("failed to find S3 backup set in overview")
	}

	drillResp, drillBody := ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/backup/sets/%s/drills", srvA.ID, s3SetID),
		biz.RecordRestoreDrillRequest{
			Outcome: "succeeded",
			Notes:   "Restored S3 backup set onto isolated drill container :55432 and verified orders count.",
		},
		sessionCookie,
	)
	if drillResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST restore drill = %d: %s", drillResp.StatusCode, string(drillBody))
	}

	// 8. Test Schedule triggering, active-conflict `skipped` recording, and Agent lease expiry -> `needs_reconciliation` -> `sync_info` auto-reconciliation!
	stopAgentA() // Pause background agent so we can drive lease expiry and deterministic schedule timing.
	for !agentExited.Load() {
		time.Sleep(15 * time.Millisecond)
	}

	setClock := func(tsVal time.Time) {
		ts.Backups.SetClockForTest(func() time.Time { return tsVal })
	}
	fixedClock := time.Date(2026, time.December, 13, 1, 59, 0, 0, time.UTC) // Sunday 01:59 UTC
	setClock(fixedClock)

	schedResp, schedBody := ts.RequestJSON(
		http.MethodPut,
		fmt.Sprintf("/api/v1/servers/%s/backup/schedules", srvA.ID),
		biz.SaveSchedulesRequest{
			Timezone: "UTC",
			Schedules: []biz.BackupScheduleItemInput{
				{BackupType: "full", WeekDays: []int{0}, LocalTime: "02:00", Enabled: true},
				{BackupType: "diff", WeekDays: []int{1, 2, 3, 4, 5, 6}, LocalTime: "02:00", Enabled: true},
			},
		},
		sessionCookie,
	)
	if schedResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT schedules = %d: %s", schedResp.StatusCode, string(schedBody))
	}

	// Advance clock to Sunday 02:01 UTC -> scheduler enqueues Sunday 02:00 Full backup!
	fixedClock = time.Date(2026, time.December, 13, 2, 1, 0, 0, time.UTC)
	setClock(fixedClock)
	ts.Backups.RunSchedulerStep(t.Context())

	// Claim the scheduled Full job manually as agent, then let its 60s lease expire WITHOUT completing (simulating agent crash).
	claimResp, claimBody := agentRequestJSON(t, ts, rotatedTok.Token, "/api/v1/agent/jobs/claim", map[string]any{"waitSeconds": 0})
	if claimResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 claiming scheduled full job, got %d: %s", claimResp.StatusCode, string(claimBody))
	}
	var claimedSched biz.AgentClaimedJobDTO
	_ = json.Unmarshal(claimBody, &claimedSched)

	// Advance clock by 2 minutes (>60s lease TTL) -> RunSchedulerStep marks job as `needs_reconciliation`!
	fixedClock = fixedClock.Add(2 * time.Minute)
	setClock(fixedClock)
	ts.Backups.RunSchedulerStep(t.Context())

	// While in `needs_reconciliation`, manual backups are blocked with 409, AND Monday 02:00 scheduled Diff records as `skipped`!
	blockedResp, _ := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srvA.ID), biz.TriggerBackupRunRequest{
		Action:     "backup",
		BackupType: "diff",
	}, sessionCookie)
	if blockedResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 backup_reconciliation_required while job awaits reconciliation, got %d", blockedResp.StatusCode)
	}

	fixedClock = time.Date(2026, time.December, 14, 2, 1, 0, 0, time.UTC) // Monday 02:01 UTC
	setClock(fixedClock)
	ts.Backups.RunSchedulerStep(t.Context())

	_, ovBytes := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srvA.ID), nil, sessionCookie)
	var ovRecon biz.BackupOverviewDTO
	_ = json.Unmarshal(ovBytes, &ovRecon)
	if !ovRecon.AwaitingReconcile {
		t.Fatalf("expected AwaitingReconcile=true after lease expiry")
	}
	hasSkippedMon := false
	for _, r := range ovRecon.Runs {
		if r.Status == "skipped" && strings.Contains(r.SkipReason, "reconciliation") {
			hasSkippedMon = true
		}
	}
	if !hasSkippedMon {
		t.Fatalf("expected Monday scheduled diff to be recorded as skipped due to awaiting reconciliation")
	}

	// Reconnect agent and trigger `sync_info` -> agent fetches repository `info`, confirming whether the interrupted
	// backup wrote a set and automatically resolving `needs_reconciliation`!
	syncResp, syncBody := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srvA.ID), biz.TriggerBackupRunRequest{
		Action: "sync_info",
	}, sessionCookie)
	if syncResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST sync_info = %d: %s", syncResp.StatusCode, string(syncBody))
	}
	if executed, err := agentA.PollOnce(t.Context(), 1); err != nil || !executed {
		t.Fatalf("expected PollOnce to execute sync_info: executed=%v err=%v", executed, err)
	}

	_, ovResolvedBytes := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srvA.ID), nil, sessionCookie)
	var ovResolved biz.BackupOverviewDTO
	_ = json.Unmarshal(ovResolvedBytes, &ovResolved)
	if ovResolved.AwaitingReconcile {
		t.Fatalf("expected AwaitingReconcile=false after sync_info auto-reconciliation")
	}

	// 9. Verify granular read-only backup endpoints (agent-token, repository, schedules, runs, sets)
	for _, subPath := range []string{"agent-token", "repository", "schedules", "runs", "sets"} {
		gResp, gBody := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/%s", srvA.ID, subPath), nil, sessionCookie)
		if gResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /backup/%s = %d: %s", subPath, gResp.StatusCode, string(gBody))
		}
	}
}

type flakyCompleteRoundTripper struct {
	base             http.RoundTripper
	completeFailures atomic.Int32
}

func (f *flakyCompleteRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/complete") {
		rem := f.completeFailures.Add(-1)
		if rem == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		if rem == 0 {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("upstream restarting")),
				Request:    req,
			}, nil
		}
	}
	return f.base.RoundTrip(req)
}

func TestBackupsCompletionRetryWALTransitionsAndReconciliationUnblockIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	srv := registerTestServer(t, ts, pg, cookie, "Resilience Backup Primary", false)

	sysID := ""
	if srv.Probe != nil {
		sysID = srv.Probe.SystemIdentifier
	}
	pgDataDir := writeFakePGData(t, sysID)
	fakeStateDir := filepath.Join(t.TempDir(), "fake-pgbr")
	fakeBin := buildFakePGBackRestExecutable(t, fakeStateDir)

	resp, body := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/agent-token", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issue token = %d: %s", resp.StatusCode, string(body))
	}
	var tok biz.IssueAgentTokenResponse
	_ = json.Unmarshal(body, &tok)

	baseTransport := ts.Client.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	flakyRT := &flakyCompleteRoundTripper{base: baseTransport}
	agentClient := &http.Client{Transport: flakyRT, Timeout: 15 * time.Second}

	agent, err := pgbackrest.NewAgent(pgbackrest.AgentConfig{
		ServerURL:         ts.Server.URL,
		Token:             tok.Token,
		WorkDir:           filepath.Join(t.TempDir(), "agent-work"),
		PGDataPath:        pgDataDir,
		PGPort:            pg.Port,
		PGUser:            pg.AdminUser,
		BinaryPath:        fakeBin,
		PollWaitSeconds:   1,
		HeartbeatInterval: 80 * time.Millisecond,
		HTTPClient:        agentClient,
	})
	if err != nil {
		t.Fatal(err)
	}

	repo1Dir := filepath.Join(t.TempDir(), "repo-1")
	resp, body = ts.RequestJSON(http.MethodPut, fmt.Sprintf("/api/v1/servers/%s/backup/repository", srv.ID), biz.SaveRepositoryRequest{
		Stanza:        "resilience",
		Kind:          "disk",
		RepoPath:      repo1Dir,
		RetentionFull: 2,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save repo 1 = %d: %s", resp.StatusCode, string(body))
	}

	// 1. Verify /complete retries transparently across network drop + HTTP 502!
	flakyRT.completeFailures.Store(2)
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/repository/verify", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("verify repo 1 = %d: %s", resp.StatusCode, string(body))
	}
	if executed, pErr := agent.PollOnce(t.Context(), 1); pErr != nil || !executed {
		t.Fatalf("PollOnce verify with transient /complete failures: executed=%v err=%v", executed, pErr)
	}

	_, ovBody := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	var ov biz.BackupOverviewDTO
	_ = json.Unmarshal(ovBody, &ov)
	if ov.Repository == nil || ov.Repository.Status != "active" || !ov.Repository.WALArchiveOK {
		t.Fatalf("expected active repo with walArchiveOk=true after retried /complete, got %+v", ov.Repository)
	}
	if ov.PGVersion == "" {
		t.Fatalf("expected BackupOverviewDTO.PGVersion to be populated")
	}

	// 2. Verify walArchiveOk resets 1 -> 0 when WAL archiving breaks during sync_info, and recovers 0 -> 1!
	_ = os.WriteFile(filepath.Join(fakeStateDir, "FAIL_STAGE"), []byte("archive_check"), 0o600)
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srv.ID), biz.TriggerBackupRunRequest{
		Action: "sync_info",
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger sync_info (broken WAL) = %d: %s", resp.StatusCode, string(body))
	}
	if executed, pErr := agent.PollOnce(t.Context(), 1); pErr != nil || !executed {
		t.Fatalf("PollOnce sync_info (broken WAL): executed=%v err=%v", executed, pErr)
	}

	_, ovBody = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	ov = biz.BackupOverviewDTO{}
	_ = json.Unmarshal(ovBody, &ov)
	if ov.Repository.WALArchiveOK {
		t.Fatalf("expected walArchiveOk to drop from true -> false when WAL archive check fails")
	}
	if !strings.Contains(strings.ToLower(ov.Repository.LastError), "archive") {
		t.Fatalf("expected lastError to surface archive check failure, got %q", ov.Repository.LastError)
	}

	_ = os.Remove(filepath.Join(fakeStateDir, "FAIL_STAGE"))
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srv.ID), biz.TriggerBackupRunRequest{
		Action: "sync_info",
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger sync_info (recovered WAL) = %d: %s", resp.StatusCode, string(body))
	}
	if executed, pErr := agent.PollOnce(t.Context(), 1); pErr != nil || !executed {
		t.Fatalf("PollOnce sync_info (recovered WAL): executed=%v err=%v", executed, pErr)
	}
	_, ovBody = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	ov = biz.BackupOverviewDTO{}
	_ = json.Unmarshal(ovBody, &ov)
	if !ov.Repository.WALArchiveOK || ov.Repository.LastError != "" {
		t.Fatalf("expected walArchiveOk=true and empty lastError after recovery, got wal=%v err=%q", ov.Repository.WALArchiveOK, ov.Repository.LastError)
	}

	// 3. Verify automatic sync_info self-healing when an agent reconnects after lease expiry (no manual sync_info click!).
	now := time.Now().UTC()
	setClock := func(tsVal time.Time) {
		ts.Backups.SetClockForTest(func() time.Time { return tsVal })
	}
	setClock(now)

	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srv.ID), biz.TriggerBackupRunRequest{
		Action:     "backup",
		BackupType: "full",
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger full backup = %d: %s", resp.StatusCode, string(body))
	}
	waitZero := 0
	claimResp, claimBody := agentRequestJSON(t, ts, tok.Token, "/api/v1/agent/jobs/claim", biz.AgentClaimRequest{WaitSeconds: &waitZero})
	if claimResp.StatusCode != http.StatusOK {
		t.Fatalf("claim full backup = %d: %s", claimResp.StatusCode, string(claimBody))
	}

	// Expire lease -> needs_reconciliation
	now = now.Add(2 * time.Minute)
	setClock(now)
	ts.Backups.RunSchedulerStep(t.Context())

	_, ovBody = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	ov = biz.BackupOverviewDTO{}
	_ = json.Unmarshal(ovBody, &ov)
	if !ov.AwaitingReconcile {
		t.Fatalf("expected AwaitingReconcile=true after lease expiry")
	}

	// Agent simply polls /jobs/claim on reconnect -> auto-enqueues & runs system sync_info -> resolves AwaitingReconcile!
	if executed, pErr := agent.PollOnce(t.Context(), 1); pErr != nil || !executed {
		t.Fatalf("expected reconnect PollOnce to auto-enqueue and execute sync_info: executed=%v err=%v", executed, pErr)
	}
	_, ovBody = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	ov = biz.BackupOverviewDTO{}
	_ = json.Unmarshal(ovBody, &ov)
	if ov.AwaitingReconcile {
		t.Fatalf("expected AwaitingReconcile=false after agent reconnect auto-sync_info")
	}

	// 4. Verify replacing a repository closes orphaned needs_reconciliation jobs, and manually reconciling
	//    an expired verify_and_init job transitions the new repository from 'verifying' -> 'active'!
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/runs", srv.ID), biz.TriggerBackupRunRequest{
		Action:     "backup",
		BackupType: "full",
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger 2nd full backup = %d: %s", resp.StatusCode, string(body))
	}
	claimResp, _ = agentRequestJSON(t, ts, tok.Token, "/api/v1/agent/jobs/claim", biz.AgentClaimRequest{WaitSeconds: &waitZero})
	if claimResp.StatusCode != http.StatusOK {
		t.Fatalf("claim 2nd full = %d", claimResp.StatusCode)
	}
	now = now.Add(2 * time.Minute)
	setClock(now)
	ts.Backups.RunSchedulerStep(t.Context())

	// Replace repo 1 with repo 2 while repo 1 has a needs_reconciliation job!
	repo2Dir := filepath.Join(t.TempDir(), "repo-2")
	resp, body = ts.RequestJSON(http.MethodPut, fmt.Sprintf("/api/v1/servers/%s/backup/repository", srv.ID), biz.SaveRepositoryRequest{
		Stanza:        "resilience",
		Kind:          "disk",
		RepoPath:      repo2Dir,
		RetentionFull: 2,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replace with repo 2 = %d: %s", resp.StatusCode, string(body))
	}

	_, ovBody = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	ov = biz.BackupOverviewDTO{}
	_ = json.Unmarshal(ovBody, &ov)
	if ov.AwaitingReconcile {
		t.Fatalf("expected replacing active repository to clear orphaned needs_reconciliation block")
	}

	// Queue verify_and_init on repo 2 -> claim -> expire into needs_reconciliation -> manually reconcile as succeeded!
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/repository/verify", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("verify repo 2 = %d: %s", resp.StatusCode, string(body))
	}
	claimResp, claimBody = agentRequestJSON(t, ts, tok.Token, "/api/v1/agent/jobs/claim", biz.AgentClaimRequest{WaitSeconds: &waitZero})
	if claimResp.StatusCode != http.StatusOK {
		t.Fatalf("claim repo 2 verify = %d: %s", claimResp.StatusCode, string(claimBody))
	}
	var claimedVerify biz.AgentClaimedJobDTO
	_ = json.Unmarshal(claimBody, &claimedVerify)

	now = now.Add(2 * time.Minute)
	setClock(now)
	ts.Backups.RunSchedulerStep(t.Context())

	recResp, recBody := ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/jobs/%s/reconcile", srv.ID, claimedVerify.JobID),
		biz.ReconcileJobRequest{
			Outcome: "succeeded",
			Note:    "Verified stanza-create and archive-check succeeded on db-host-01.",
		},
		cookie,
	)
	if recResp.StatusCode != http.StatusOK {
		t.Fatalf("manual reconcile verify_and_init = %d: %s", recResp.StatusCode, string(recBody))
	}

	_, ovBody = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	ov = biz.BackupOverviewDTO{}
	_ = json.Unmarshal(ovBody, &ov)
	if ov.AwaitingReconcile || ov.Repository == nil || ov.Repository.Status != "active" {
		t.Fatalf("expected repo 2 status='active' and awaitingReconcile=false after manual verify reconciliation, got awaiting=%v repo=%+v", ov.AwaitingReconcile, ov.Repository)
	}
}

func TestBackupsValidationMissedWindowsAndRestoreDrillIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	srv := registerTestServer(t, ts, pg, cookie, "Restore Drill PG", false)
	base := "/api/v1/servers/" + srv.ID + "/backup"

	// 1. Repository validation errors covering every mapRepoValidationErr branch
	for _, tc := range []struct {
		name string
		req  biz.SaveRepositoryRequest
	}{
		{"invalid stanza", biz.SaveRepositoryRequest{Stanza: "bad stanza!", Kind: "disk", RepoPath: "/tmp/repo"}},
		{"invalid retentionFull", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "disk", RepoPath: "/tmp/repo", RetentionFull: 150}},
		{"relative repoPath", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "disk", RepoPath: "relative/path"}},
		{"invalid kind", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "gcs", RepoPath: "/tmp/repo"}},
		{"missing s3Bucket", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "s3", S3Region: "us-east-1"}},
		{"missing s3Region", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "s3", S3Bucket: "valid-bucket"}},
		{"invalid s3PathPrefix", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "s3", S3Bucket: "valid-bucket", S3Region: "us-east-1", S3PathPrefix: "/bad\tprefix"}},
		{"invalid s3Endpoint", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "s3", S3Bucket: "valid-bucket", S3Region: "us-east-1", S3Endpoint: "bad endpoint!"}},
		{"invalid s3AuthMode", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "s3", S3Bucket: "valid-bucket", S3Region: "us-east-1", S3AuthMode: "static"}},
		{"invalid s3KeyEnv", biz.SaveRepositoryRequest{Stanza: "ok-stanza", Kind: "s3", S3Bucket: "valid-bucket", S3Region: "us-east-1", S3AuthMode: "env", S3KeyEnv: "lowercase_bad"}},
	} {
		r, b := ts.RequestJSON(http.MethodPut, base+"/repository", tc.req, cookie)
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("repo validation %s = %d, want 400: %s", tc.name, r.StatusCode, string(b))
		}
	}

	// 2. Setup valid disk repo, agent token, fake pgBackRest, and run initial Full backup
	sysID := ""
	if srv.Probe != nil {
		sysID = srv.Probe.SystemIdentifier
	}
	pgDataDir := writeFakePGData(t, sysID)
	fakeStateDir := filepath.Join(t.TempDir(), "fake-pgbr-drill")
	fakeBin := buildFakePGBackRestExecutable(t, fakeStateDir)

	var tok biz.IssueAgentTokenResponse
	ts.MustJSON(http.MethodPost, base+"/agent-token", nil, cookie, http.StatusOK, &tok)

	repoDir := filepath.Join(t.TempDir(), "drill-repo")
	ts.MustJSON(http.MethodPut, base+"/repository", biz.SaveRepositoryRequest{
		Stanza:        "drill-main",
		Kind:          "disk",
		RepoPath:      repoDir,
		RetentionFull: 2,
	}, cookie, http.StatusOK, nil)

	agentNoDrill, err := pgbackrest.NewAgent(pgbackrest.AgentConfig{
		ServerURL:          ts.Server.URL,
		Token:              tok.Token,
		WorkDir:            filepath.Join(t.TempDir(), "agent-nodrill"),
		PGDataPath:         pgDataDir,
		PGPort:             pg.Port,
		PGUser:             pg.AdminUser,
		BinaryPath:         fakeBin,
		PollWaitSeconds:    1,
		HeartbeatInterval:  80 * time.Millisecond,
		HTTPClient:         ts.Client,
		AllowRestoreDrills: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify repo & take one full backup
	ts.MustJSON(http.MethodPost, base+"/repository/verify", nil, cookie, http.StatusAccepted, nil)
	if ok, err := agentNoDrill.PollOnce(t.Context(), 1); err != nil || !ok {
		t.Fatalf("verify PollOnce: ok=%v err=%v", ok, err)
	}
	ts.MustJSON(http.MethodPost, base+"/runs", biz.TriggerBackupRunRequest{Action: "backup", BackupType: "full"}, cookie, http.StatusAccepted, nil)
	if ok, err := agentNoDrill.PollOnce(t.Context(), 1); err != nil || !ok {
		t.Fatalf("full backup PollOnce: ok=%v err=%v", ok, err)
	}

	var ov biz.BackupOverviewDTO
	ts.MustJSON(http.MethodGet, base+"/overview", nil, cookie, http.StatusOK, &ov)
	if len(ov.Sets) != 1 {
		t.Fatalf("expected 1 backup set, got %+v", ov.Sets)
	}
	setID := ov.Sets[0].ID

	// 3. RecordRestoreDrill validation errors & date parsing & failed outcome
	for _, tc := range []struct {
		name  string
		path  string
		body  biz.RecordRestoreDrillRequest
		want  int
	}{
		{"invalid outcome", base + "/sets/" + setID + "/drills", biz.RecordRestoreDrillRequest{Outcome: "unknown", Notes: "ok"}, http.StatusBadRequest},
		{"empty notes", base + "/sets/" + setID + "/drills", biz.RecordRestoreDrillRequest{Outcome: "succeeded", Notes: "   "}, http.StatusBadRequest},
		{"invalid verifiedAt", base + "/sets/" + setID + "/drills", biz.RecordRestoreDrillRequest{Outcome: "succeeded", Notes: "ok", VerifiedAt: "yesterday"}, http.StatusBadRequest},
		{"unknown set", base + "/sets/bks_missing/drills", biz.RecordRestoreDrillRequest{Outcome: "succeeded", Notes: "ok"}, http.StatusNotFound},
		{"unknown server", "/api/v1/servers/srv_missing/backup/sets/" + setID + "/drills", biz.RecordRestoreDrillRequest{Outcome: "succeeded", Notes: "ok"}, http.StatusNotFound},
	} {
		r, b := ts.RequestJSON(http.MethodPost, tc.path, tc.body, cookie)
		if r.StatusCode != tc.want {
			t.Fatalf("record drill %s = %d, want %d: %s", tc.name, r.StatusCode, tc.want, string(b))
		}
	}
	var manualDrill biz.RestoreDrillDTO
	ts.MustJSON(http.MethodPost, base+"/sets/"+setID+"/drills", biz.RecordRestoreDrillRequest{
		Outcome:    "failed",
		Notes:      "Manual check saw missing WAL segment on test box.",
		VerifiedAt: "2026-12-10",
	}, cookie, http.StatusCreated, &manualDrill)
	if manualDrill.Outcome != "failed" || !strings.HasPrefix(manualDrill.VerifiedAt, "2026-12-10T") {
		t.Fatalf("unexpected manual drill DTO: %+v", manualDrill)
	}

	// 4. Automated restore_drill: validation, disabled-on-agent rejection, full success, restore failure redaction, early postgres exit
	resp, _ := ts.RequestJSON(http.MethodPost, base+"/runs", biz.TriggerBackupRunRequest{Action: "restore_drill", BackupSetID: "bks_missing"}, cookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("restore_drill unknown set = %d, want 404", resp.StatusCode)
	}

	// Agent without AllowRestoreDrills refuses cleanly
	var deniedRun biz.BackupRunDTO
	ts.MustJSON(http.MethodPost, base+"/runs", biz.TriggerBackupRunRequest{Action: "restore_drill", BackupSetID: setID}, cookie, http.StatusAccepted, &deniedRun)
	if ok, err := agentNoDrill.PollOnce(t.Context(), 1); err != nil || !ok {
		t.Fatalf("denied restore_drill PollOnce: ok=%v err=%v", ok, err)
	}
	ovAfterDeny := waitForBackupRunTerminal(t, ts, cookie, srv.ID, deniedRun.ID, 3*time.Second)
	if ovAfterDeny.Runs[0].Status != "failed" || !strings.Contains(ovAfterDeny.Runs[0].ErrorMessage, "allow-restore-drills") {
		t.Fatalf("expected allow-restore-drills failure, got %+v", ovAfterDeny.Runs[0])
	}

	// Install fake `postgres` & `psql` shims on PATH so verifyRestoredCluster runs end-to-end in-process!
	fakePGToolsDir := t.TempDir()
	fakePGExitFlag := filepath.Join(fakePGToolsDir, "PG_FAIL_EXIT")
	fakePostgresScript := fmt.Sprintf(`#!/bin/sh
if [ -f %q ]; then
  echo "FATAL: simulated corrupt pg_control during isolated startup" >&2
  exit 1
fi
trap 'exit 0' INT TERM
while true; do sleep 1; done
`, fakePGExitFlag)
	fakePsqlScript := fmt.Sprintf(`#!/bin/sh
if [ -f %q ]; then
  exit 1
fi
echo "t"
exit 0
`, fakePGExitFlag)
	if err := os.WriteFile(filepath.Join(fakePGToolsDir, "postgres"), []byte(fakePostgresScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakePGToolsDir, "psql"), []byte(fakePsqlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakePGToolsDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	agentWithDrill, err := pgbackrest.NewAgent(pgbackrest.AgentConfig{
		ServerURL:          ts.Server.URL,
		Token:              tok.Token,
		WorkDir:            filepath.Join(t.TempDir(), "agent-drill"),
		PGDataPath:         pgDataDir,
		PGPort:             pg.Port,
		PGUser:             pg.AdminUser,
		BinaryPath:         fakeBin,
		PollWaitSeconds:    1,
		HeartbeatInterval:  80 * time.Millisecond,
		HTTPClient:         ts.Client,
		AllowRestoreDrills: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Happy path automated isolated restore drill
	var okDrillRun biz.BackupRunDTO
	ts.MustJSON(http.MethodPost, base+"/runs", biz.TriggerBackupRunRequest{Action: "restore_drill", BackupSetID: setID}, cookie, http.StatusAccepted, &okDrillRun)
	if ok, err := agentWithDrill.PollOnce(t.Context(), 1); err != nil || !ok {
		t.Fatalf("ok restore_drill PollOnce: ok=%v err=%v", ok, err)
	}
	ovAfterDrill := waitForBackupRunTerminal(t, ts, cookie, srv.ID, okDrillRun.ID, 5*time.Second)
	if ovAfterDrill.Runs[0].Status != "succeeded" {
		t.Fatalf("expected automated restore_drill succeeded, got %+v", ovAfterDrill.Runs[0])
	}
	if ovAfterDrill.Sets[0].LatestDrill == nil || ovAfterDrill.Sets[0].LatestDrill.Outcome != "succeeded" ||
		!strings.Contains(ovAfterDrill.Sets[0].LatestDrill.Notes, "private socket") {
		t.Fatalf("expected automated restore drill recorded on set, got %+v", ovAfterDrill.Sets[0].LatestDrill)
	}

	// Restore CLI failure redacts secrets
	_ = os.WriteFile(filepath.Join(fakeStateDir, "FAIL_STAGE"), []byte("restore"), 0o600)
	var failRestoreRun biz.BackupRunDTO
	ts.MustJSON(http.MethodPost, base+"/runs", biz.TriggerBackupRunRequest{Action: "restore_drill", BackupSetID: setID}, cookie, http.StatusAccepted, &failRestoreRun)
	if ok, err := agentWithDrill.PollOnce(t.Context(), 1); err != nil || !ok {
		t.Fatalf("fail restore_drill PollOnce: ok=%v err=%v", ok, err)
	}
	_ = os.Remove(filepath.Join(fakeStateDir, "FAIL_STAGE"))
	ovFailRestore := waitForBackupRunTerminal(t, ts, cookie, srv.ID, failRestoreRun.ID, 5*time.Second)
	if ovFailRestore.Runs[0].Status != "failed" || strings.Contains(ovFailRestore.Runs[0].ErrorMessage, "TOPSECRET123") {
		t.Fatalf("expected failed restore without secret leak, got %+v", ovFailRestore.Runs[0])
	}

	// Isolated postgres exits early -> error captures postgres.log
	_ = os.WriteFile(fakePGExitFlag, []byte("1"), 0o600)
	var failPGStartRun biz.BackupRunDTO
	ts.MustJSON(http.MethodPost, base+"/runs", biz.TriggerBackupRunRequest{Action: "restore_drill", BackupSetID: setID}, cookie, http.StatusAccepted, &failPGStartRun)
	if ok, err := agentWithDrill.PollOnce(t.Context(), 1); err != nil || !ok {
		t.Fatalf("early-exit restore_drill PollOnce: ok=%v err=%v", ok, err)
	}
	_ = os.Remove(fakePGExitFlag)
	ovFailPG := waitForBackupRunTerminal(t, ts, cookie, srv.ID, failPGStartRun.ID, 5*time.Second)
	if ovFailPG.Runs[0].Status != "failed" || !strings.Contains(ovFailPG.Runs[0].ErrorMessage, "simulated corrupt pg_control") {
		t.Fatalf("expected early postgres exit log detail, got %+v", ovFailPG.Runs[0])
	}

	// 5. Missed-window recovery on startup (recoverMissedWindowsOnStartup + AdvanceScheduleMissedWindow)
	pastDue := time.Date(2026, time.December, 13, 1, 59, 0, 0, time.UTC)
	ts.Backups.SetClockForTest(func() time.Time { return pastDue })
	ts.MustJSON(http.MethodPut, base+"/schedules", biz.SaveSchedulesRequest{
		Timezone: "UTC",
		Schedules: []biz.BackupScheduleItemInput{
			{BackupType: "full", WeekDays: []int{0}, LocalTime: "02:00", Enabled: true},
		},
	}, cookie, http.StatusOK, nil)

	// Simulate downtime of 10 minutes past the Sunday 02:00 window and start scheduler -> advances schedule without catch-up!
	afterDowntime := time.Date(2026, time.December, 13, 2, 10, 0, 0, time.UTC)
	ts.Backups.SetClockForTest(func() time.Time { return afterDowntime })
	schedCtx, cancelSched := context.WithCancel(t.Context())
	if err := ts.Backups.StartScheduler(schedCtx); err != nil {
		t.Fatalf("StartScheduler missed window recovery: %v", err)
	}
	cancelSched()

	_, auditBody := ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/audit-events?limit=20", nil, cookie)
	if !strings.Contains(string(auditBody), "backup.schedule_missed_downtime") {
		t.Fatalf("expected backup.schedule_missed_downtime audit event, got %s", string(auditBody))
	}
}
