package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
)

const (
	physicalPGPassword = "isolated-pgone-postgres"
	physicalStanza     = "pgone-drill"
	physicalConfig     = "/tmp/pgone-agent/pgbackrest.conf"
	physicalS3User     = "pgone-drill"
	physicalS3Password = "isolated-pgone-s3-secret"
)

// The standard suite covers scheduler and failure paths with a simulated CLI.
// This opt-in test runs the control plane, agent, archive-push, backup, and restore with real binaries.
func TestPGBackRestPhysicalBackupAndRestoreIntegration(t *testing.T) {
	image := os.Getenv("PGONE_TEST_PGBACKREST_IMAGE")
	if image == "" {
		t.Skip("set PGONE_TEST_PGBACKREST_IMAGE to a PostgreSQL image with pgBackRest installed")
	}
	binary := filepath.Join(t.TempDir(), "pg-one")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./cmd/pg-one")
	build.Dir = "../.."
	build.Env = append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build Linux pg-one: %v\n%s", err, output)
	}

	t.Run("disk", func(t *testing.T) {
		t.Parallel()
		testPhysicalBackup(t, image, binary, "", "", biz.SaveRepositoryRequest{
			Stanza: physicalStanza, Kind: "disk", RepoPath: "/tmp/pgone-repo", RetentionFull: 1,
		})
	})
	t.Run("s3", func(t *testing.T) {
		t.Parallel()
		network, cert := startPhysicalS3(t)
		testPhysicalBackup(t, image, binary, network, cert, biz.SaveRepositoryRequest{
			Stanza: physicalStanza, Kind: "s3", S3Bucket: "pgone-drill", S3Region: "us-east-1",
			S3Endpoint: "pgone-s3", S3PathPrefix: "/repository", S3URIStyle: "path",
			S3AuthMode: "env", RetentionFull: 1,
		})
	})
}

func testPhysicalBackup(t *testing.T, image, binary, network, cert string, repo biz.SaveRepositoryRequest) {
	t.Helper()
	args := []string{"run", "--detach", "--rm", "-p", "127.0.0.1::5000",
		"-e", "POSTGRES_PASSWORD=" + physicalPGPassword}
	if network != "" {
		args = append(args, "--network", network)
	}
	container := physicalDocker(t, append(args, image, "postgres", "-c", "archive_mode=on",
		"-c", "archive_command=pgbackrest --config="+physicalConfig+" --stanza="+physicalStanza+" archive-push %p")...)
	removePhysicalContainer(t, container)
	waitPhysical(t, 35*time.Second, func() bool {
		return exec.Command("docker", "exec", container, "pg_isready", "-h", "127.0.0.1", "-U", "postgres").Run() == nil
	})
	pgdata := physicalDocker(t, "exec", container, "printenv", "PGDATA")
	physicalDocker(t, "cp", binary, container+":/tmp/pg-one")
	if cert != "" {
		physicalDocker(t, "cp", cert, container+":/usr/local/share/ca-certificates/pgone-drill.crt")
		physicalDocker(t, "exec", container, "update-ca-certificates")
	}
	physicalDocker(t, "exec", "-d", "-u", "postgres", "-e", "PGONE_ADDR=0.0.0.0:5000",
		"-e", "PGONE_DATA_DIR=/tmp/pgone-control", container, "/tmp/pg-one")
	origin := "http://" + physicalDocker(t, "port", container, "5000/tcp")
	client := &http.Client{Timeout: 5 * time.Second}
	waitPhysical(t, 15*time.Second, func() bool {
		resp, err := client.Get(origin + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	ts := &TestServer{T: t, Origin: origin, Server: &httptest.Server{URL: origin}, Client: client}
	cookie := bootstrapSignedInAdmin(t, ts)
	var server biz.Server
	physicalAPI(t, ts, cookie, "POST", "/api/v1/servers", biz.CreateServerRequest{
		Name: "Physical backup fixture", Host: "127.0.0.1", Port: 5432, MaintenanceDatabase: "postgres",
		TLSMode: "disable", AdminUsername: "postgres", AdminPassword: physicalPGPassword,
	}, http.StatusCreated, &server)
	base := "/api/v1/servers/" + server.ID + "/backup"
	var token biz.IssueAgentTokenResponse
	physicalAPI(t, ts, cookie, "POST", base+"/agent-token", nil, http.StatusOK, &token)
	physicalDocker(t, "exec", "-d", "-u", "postgres",
		"-e", "PGONE_AGENT_TOKEN="+token.Token, "-e", "AWS_ACCESS_KEY_ID="+physicalS3User,
		"-e", "AWS_SECRET_ACCESS_KEY="+physicalS3Password, container,
		"/tmp/pg-one", "agent", "--pg-data="+pgdata, "--work-dir=/tmp/pgone-agent",
		"--pg-user=postgres", "--pg-socket=/var/run/postgresql", "--poll-wait=1", "--allow-restore-drills")

	overview := func() biz.BackupOverviewDTO {
		var result biz.BackupOverviewDTO
		physicalAPI(t, ts, cookie, "GET", base+"/overview", nil, http.StatusOK, &result)
		return result
	}
	waitPhysical(t, 10*time.Second, func() bool { return overview().Agent.Online })
	physicalAPI(t, ts, cookie, "PUT", base+"/repository", repo, http.StatusOK, nil)

	run := func(path string, input any) biz.BackupRunDTO {
		var queued, result biz.BackupRunDTO
		physicalAPI(t, ts, cookie, "POST", path, input, http.StatusAccepted, &queued)
		waitPhysical(t, 55*time.Second, func() bool {
			for _, item := range overview().Runs {
				if item.ID == queued.ID && item.Status != "queued" && item.Status != "running" {
					result = item
					return true
				}
			}
			return false
		})
		requirePhysicalRun(t, result)
		return result
	}
	run(base+"/repository/verify", nil)
	psql := func(port, sql string) string {
		return physicalDocker(t, "exec", "-u", "postgres", container, "psql", "-XAt", "-v", "ON_ERROR_STOP=1",
			"-p", port, "-U", "postgres", "-d", "postgres", "-c", sql)
	}
	psql("5432", "CREATE TABLE backup_drill (id integer PRIMARY KEY); INSERT INTO backup_drill VALUES (1)")
	full := run(base+"/runs", biz.TriggerBackupRunRequest{Action: "backup", BackupType: "full"})
	psql("5432", "INSERT INTO backup_drill VALUES (2)")

	// Allow a few seconds for saving the next UTC minute, even near a minute boundary.
	at := time.Now().UTC().Add(7 * time.Second).Truncate(time.Minute).Add(time.Minute)
	physicalAPI(t, ts, cookie, "PUT", base+"/schedules", biz.SaveSchedulesRequest{
		Timezone: "UTC", Schedules: []biz.BackupScheduleItemInput{{
			BackupType: "diff", WeekDays: []int{int(at.Weekday())}, LocalTime: at.Format("15:04"), Enabled: true,
		}},
	}, http.StatusOK, nil)
	var diff biz.BackupRunDTO
	waitPhysical(t, time.Until(at)+55*time.Second, func() bool {
		for _, item := range overview().Runs {
			if item.RequestedType == "diff" && item.Status != "queued" && item.Status != "running" {
				diff = item
				return true
			}
		}
		return false
	})
	requirePhysicalRun(t, diff)
	if diff.Source != "schedule" || diff.ActualType != "diff" || diff.BackupSetLabel == "" {
		t.Fatalf("expected scheduled differential backup: %+v", diff)
	}
	diffSetFound := false
	for _, set := range overview().Sets {
		if set.Label == diff.BackupSetLabel && set.ParentLabel == full.BackupSetLabel && set.Availability == "available" {
			diffSetFound = true
		}
	}
	if !diffSetFound {
		t.Fatalf("differential %s missing its available parent %s", diff.BackupSetLabel, full.BackupSetLabel)
	}

	physicalDocker(t, "exec", "-u", "postgres", container, "pgbackrest", "--config="+physicalConfig,
		"--stanza="+physicalStanza, "--pg1-path=/tmp/pgone-restored", "--set="+diff.BackupSetLabel,
		"--type=immediate", "--target-action=promote", "restore")
	physicalDocker(t, "exec", "-u", "postgres", container, "pg_ctl", "-D", "/tmp/pgone-restored",
		"-l", "/tmp/pgone-restore.log", "-o", "-p 55432 -c listen_addresses='' -c archive_mode=off", "-w", "start")
	if rows := psql("55432", "SELECT string_agg(id::text, ',' ORDER BY id) FROM backup_drill"); rows != "1,2" {
		t.Fatalf("restored rows = %q, want 1,2", rows)
	}
	physicalAPI(t, ts, cookie, "POST", base+"/sets/"+diff.BackupSetID+"/drills", biz.RecordRestoreDrillRequest{
		Outcome: "succeeded", Notes: "Restored and verified rows 1 and 2 on isolated port 55432.",
	}, http.StatusCreated, nil)

	drill := run(base+"/runs", biz.TriggerBackupRunRequest{Action: "restore_drill", BackupSetID: diff.BackupSetID})
	if drill.BackupSetID != diff.BackupSetID {
		t.Fatalf("restore drill used unexpected backup set: %+v", drill)
	}
	recorded := false
	for _, set := range overview().Sets {
		if set.ID == diff.BackupSetID && set.LatestDrill != nil &&
			set.LatestDrill.Outcome == "succeeded" && strings.Contains(set.LatestDrill.Notes, "private socket") {
			recorded = true
		}
	}
	if !recorded {
		t.Fatal("automated restore outcome was not recorded")
	}
	if leftovers := physicalDocker(t, "exec", container, "find", "/tmp/pgone-agent", "-maxdepth", "1", "-type", "d", "-name", "restore-*"); leftovers != "" {
		t.Fatalf("restore drill left a temporary cluster in %s", leftovers)
	}
	if count := psql("5432", "SELECT count(*) FROM backup_drill"); count != "2" {
		t.Fatalf("original database has %s test rows after the isolated drill", count)
	}

	latest := run(base+"/runs", biz.TriggerBackupRunRequest{Action: "backup", BackupType: "full"})
	availability := map[string]string{}
	for _, set := range overview().Sets {
		availability[set.Label] = set.Availability
	}
	if availability[full.BackupSetLabel] != "expired" || availability[diff.BackupSetLabel] != "expired" ||
		availability[latest.BackupSetLabel] != "available" {
		t.Fatalf("unexpected availability after retaining one full backup: %v", availability)
	}
}

func startPhysicalS3(t *testing.T) (network, cert string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cert = filepath.Join(dir, "server.crt")
	key := filepath.Join(dir, "server.key")
	out, err := exec.CommandContext(t.Context(), "openssl", "req", "-x509", "-newkey", "rsa:2048",
		"-nodes", "-days", "1", "-subj", "/CN=pgone-s3",
		"-addext", "subjectAltName=DNS:pgone-s3,IP:127.0.0.1", "-out", cert, "-keyout", key).CombinedOutput()
	if err != nil {
		t.Fatalf("generate local S3 certificate: %v\n%s", err, out)
	}
	network = physicalDocker(t, "network", "create", fmt.Sprintf("pgone-drill-%d", time.Now().UnixNano()))
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", network).Run() })
	service := physicalDocker(t, "run", "--detach", "--network", network, "--network-alias", "pgone-s3",
		"-p", "127.0.0.1::443", "-v", dir+":/cert:ro", "--tmpfs", "/data",
		"-e", "ROOT_ACCESS_KEY="+physicalS3User, "-e", "ROOT_SECRET_KEY="+physicalS3Password,
		"ghcr.io/versity/versitygw:v1.7.0", "--port", ":443", "--cert", "/cert/server.crt",
		"--key", "/cert/server.key", "posix", "/data")
	removePhysicalContainer(t, service)
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "logs", "--tail", "20", service).CombinedOutput()
			t.Logf("S3 service: %s", logs)
		}
	})
	endpoint := "https://" + physicalDocker(t, "port", service, "443/tcp") + "/pgone-drill"
	out, err = exec.CommandContext(t.Context(), "curl", "--fail-with-body", "--silent", "--show-error",
		"--retry", "5", "--retry-connrefused", "--cacert", cert, "--aws-sigv4", "aws:amz:us-east-1:s3",
		"--user", physicalS3User+":"+physicalS3Password, "--request", "PUT", endpoint).CombinedOutput()
	if err != nil {
		t.Fatalf("create local S3 bucket: %v\n%s", err, out)
	}
	return network, cert
}

func physicalDocker(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func removePhysicalContainer(t *testing.T, id string) {
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", id).Run() })
}

func physicalAPI(t *testing.T, ts *TestServer, cookie *http.Cookie, method, path string, input any, status int, output any) {
	t.Helper()
	resp, body := ts.RequestJSON(method, path, input, cookie)
	if resp.StatusCode != status {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, resp.StatusCode, status, body)
	}
	if output != nil {
		if err := json.Unmarshal(body, output); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

func waitPhysical(t *testing.T, timeout time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("condition did not complete within %s", timeout)
}

func requirePhysicalRun(t *testing.T, run biz.BackupRunDTO) {
	t.Helper()
	if run.Status != "succeeded" {
		t.Fatalf("%s run %s (%s): %s %s", run.Action, run.ID, run.Status, run.ErrorCode, run.ErrorMessage)
	}
}
