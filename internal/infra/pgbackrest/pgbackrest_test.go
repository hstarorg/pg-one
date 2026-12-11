package pgbackrest

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderConfigDiskAndS3(t *testing.T) {
	diskINI, diskSecrets, err := RenderConfig(RenderOptions{
		Repository: RepositoryConfig{
			Stanza:        "prod-eu-1",
			RepoNumber:    1,
			Kind:          RepoKindDisk,
			RepoPath:      "/var/lib/pgbackrest/repo1",
			RetentionFull: 3,
		},
		PGDataPath: "/var/lib/postgresql/18/main",
		PGPort:     5432,
		PGUser:     "postgres",
	})
	if err != nil {
		t.Fatalf("RenderConfig disk failed: %v", err)
	}
	if len(diskSecrets) != 0 {
		t.Fatalf("expected 0 secrets for disk repo, got %d", len(diskSecrets))
	}
	for _, want := range []string{
		"repo1-type=posix",
		"repo1-path=/var/lib/pgbackrest/repo1",
		"repo1-retention-full=3",
		"[prod-eu-1]",
		"pg1-path=/var/lib/postgresql/18/main",
		"pg1-port=5432",
	} {
		if !strings.Contains(diskINI, want) {
			t.Fatalf("disk INI missing %q:\n%s", want, diskINI)
		}
	}

	env := map[string]string{
		"PGONE_S3_KEY":    "AKIAIOSFODNN7EXAMPLE",
		"PGONE_S3_SECRET": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}
	s3INI, s3Secrets, err := RenderConfig(RenderOptions{
		Repository: RepositoryConfig{
			Stanza:        "prod-s3",
			Kind:          RepoKindS3,
			RetentionFull: 2,
			S3Bucket:      "pgone-prod-backups",
			S3Region:      "eu-central-1",
			S3Endpoint:    "https://s3.eu-central-1.amazonaws.com/",
			S3PathPrefix:  "clusters/eu-1",
			S3AuthMode:    S3AuthEnv,
			S3KeyEnv:      "PGONE_S3_KEY",
			S3SecretEnv:   "PGONE_S3_SECRET",
		},
		PGDataPath: "/var/lib/postgresql/data",
		EnvLookup:  func(k string) string { return env[k] },
	})
	if err != nil {
		t.Fatalf("RenderConfig s3 failed: %v", err)
	}
	if len(s3Secrets) != 2 {
		t.Fatalf("expected 2 secrets for s3 env mode, got %d", len(s3Secrets))
	}
	for _, want := range []string{
		"repo1-type=s3",
		"repo1-path=/clusters/eu-1",
		"repo1-s3-bucket=pgone-prod-backups",
		"repo1-s3-endpoint=s3.eu-central-1.amazonaws.com",
		"repo1-s3-uri-style=path",
		"repo1-s3-key-type=shared",
	} {
		if !strings.Contains(s3INI, want) {
			t.Fatalf("s3 INI missing %q:\n%s", want, s3INI)
		}
	}

	// Missing S3 env secret must fail deterministically.
	if _, _, err := RenderConfig(RenderOptions{
		Repository: RepositoryConfig{
			Stanza:     "prod-s3",
			Kind:       RepoKindS3,
			S3Bucket:   "pgone-prod-backups",
			S3Region:   "eu-central-1",
			S3AuthMode: S3AuthEnv,
		},
		PGDataPath: "/var/lib/postgresql/data",
		EnvLookup:  func(string) string { return "" },
	}); err == nil {
		t.Fatalf("expected error when S3 env credentials are absent")
	}

	// Reject relative or traversal root paths and invalid stanza names.
	if _, err := NormalizeAndValidateRepoConfig(RepositoryConfig{
		Stanza:   "bad;rm -rf /",
		Kind:     RepoKindDisk,
		RepoPath: "/var/backups",
	}); err == nil {
		t.Fatalf("expected invalid stanza error")
	}
	if _, err := NormalizeAndValidateRepoConfig(RepositoryConfig{
		Stanza:   "valid-stanza",
		Kind:     RepoKindDisk,
		RepoPath: "relative/path",
	}); err == nil {
		t.Fatalf("expected relative repoPath error")
	}
}

func TestRedactOutput(t *testing.T) {
	raw := `ERROR: [039]: HTTP error repo1-s3-key-secret=superSecretKey123 Bearer pga_liveToken123456789 postgres://admin:dbPass99@127.0.0.1:5432/app CUSTOM_SECRET_XYZ`
	redacted := RedactOutput(raw, "CUSTOM_SECRET_XYZ")
	for _, forbidden := range []string{"superSecretKey123", "pga_liveToken123456789", "dbPass99", "CUSTOM_SECRET_XYZ"} {
		if strings.Contains(redacted, forbidden) {
			t.Fatalf("redacted output leaked %q: %s", forbidden, redacted)
		}
	}
}

func TestParseInfoJSONAndReadSystemIdentifier(t *testing.T) {
	sample := `[
	  {
	    "name": "prod-main",
	    "cipher": "none",
	    "status": {"code": 0, "message": "ok"},
	    "db": [{"id": 1, "system-id": 7384910293847561920, "version": 180000}],
	    "archive": [{"id": "18-1", "min": "0000000100000004000000A1", "max": "0000000100000004000000B9"}],
	    "backup": [
	      {
	        "label": "20261207-020004F",
	        "type": "full",
	        "error": false,
	        "timestamp": {"start": 1796608804, "stop": 1796609100},
	        "info": {"size": 4294967296, "repository": {"size": 1288490188, "delta": 1288490188}},
	        "archive": {"start": "0000000100000004000000A1", "stop": "0000000100000004000000A4"}
	      },
	      {
	        "label": "20261208-020004F_20261209-020003D",
	        "type": "diff",
	        "prior": "20261207-020004F",
	        "error": false,
	        "timestamp": {"start": 1796781603, "stop": 1796781690},
	        "info": {"size": 4310000000, "repository": {"size": 1299000000, "delta": 148897792}},
	        "archive": {"start": "0000000100000004000000B8", "stop": "0000000100000004000000B9"}
	      }
	    ]
	  }
	]`

	snap, err := ParseInfoJSON([]byte(sample), "prod-main")
	if err != nil {
		t.Fatalf("ParseInfoJSON failed: %v", err)
	}
	if snap.StatusCode != 0 || snap.PGSystemID != "7384910293847561920" || snap.PGVersion != 180000 {
		t.Fatalf("unexpected snapshot header: %+v", snap)
	}
	if len(snap.Backups) != 2 {
		t.Fatalf("expected 2 backups, got %d", len(snap.Backups))
	}
	if snap.Backups[1].BackupType != BackupTypeDiff || snap.Backups[1].ParentLabel != "20261207-020004F" {
		t.Fatalf("unexpected diff backup metadata: %+v", snap.Backups[1])
	}
	if snap.Backups[1].RepoSizeBytes != 148897792 {
		t.Fatalf("expected delta repo size 148897792, got %d", snap.Backups[1].RepoSizeBytes)
	}

	// Verify pure-Go global/pg_control system_identifier reader.
	tmpPGData := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpPGData, "global"), 0o700); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	binary.LittleEndian.PutUint64(buf[:8], 7384910293847561920)
	if err := os.WriteFile(filepath.Join(tmpPGData, "global", "pg_control"), buf, 0o600); err != nil {
		t.Fatal(err)
	}
	runner := NewRunner("pgbackrest")
	sysID, err := runner.ReadSystemIdentifier(context.Background(), tmpPGData)
	if err != nil {
		t.Fatalf("ReadSystemIdentifier failed: %v", err)
	}
	if sysID != "7384910293847561920" {
		t.Fatalf("expected 7384910293847561920, got %s", sysID)
	}
}

func TestNextRunAtDSTTransitions(t *testing.T) {
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation America/New_York: %v", err)
	}

	// 1. US Spring-Forward DST: Sunday 2026-03-08 jumps from 01:59 EST directly to 03:00 EDT.
	// A schedule at 02:30 on Sunday & Monday must skip the nonexistent Sunday 02:30 slot
	// and schedule Monday 2026-03-09 02:30 EDT instead.
	beforeSpring := time.Date(2026, time.March, 8, 1, 0, 0, 0, nyLoc).UTC()
	nextSpring, err := NextRunAt(ScheduleSpec{
		WeekDays:  []int{0, 1}, // Sunday, Monday
		LocalTime: "02:30",
		Timezone:  "America/New_York",
	}, beforeSpring)
	if err != nil {
		t.Fatalf("NextRunAt spring-forward failed: %v", err)
	}
	wantMonday := time.Date(2026, time.March, 9, 2, 30, 0, 0, nyLoc).UTC()
	if !nextSpring.Equal(wantMonday) {
		t.Fatalf("expected spring-forward skip to %s, got %s", wantMonday, nextSpring)
	}

	// 2. US Fall-Back DST: Sunday 2026-11-01 repeats 01:00..01:59 twice (first EDT -04:00, then EST -05:00).
	// Scheduling 01:30 on Sunday & Monday must fire at the FIRST 01:30 (EDT, 05:30 UTC),
	// and once `after` equals that first occurrence (05:30 UTC), NextRunAt must NOT fire again
	// at the second 01:30 (EST, 06:30 UTC) on the same Sunday — it must advance to Monday!
	beforeFall := time.Date(2026, time.November, 1, 4, 0, 0, 0, time.UTC) // 00:00 EDT
	firstFall, err := NextRunAt(ScheduleSpec{
		WeekDays:  []int{0, 1},
		LocalTime: "01:30",
		Timezone:  "America/New_York",
	}, beforeFall)
	if err != nil {
		t.Fatalf("NextRunAt fall-back (before) failed: %v", err)
	}
	wantFirstOccurrence := time.Date(2026, time.November, 1, 5, 30, 0, 0, time.UTC) // 01:30 EDT
	if !firstFall.Equal(wantFirstOccurrence) {
		t.Fatalf("expected first fall-back occurrence %s, got %s", wantFirstOccurrence, firstFall)
	}

	afterFirstOccurrence, err := NextRunAt(ScheduleSpec{
		WeekDays:  []int{0, 1},
		LocalTime: "01:30",
		Timezone:  "America/New_York",
	}, firstFall)
	if err != nil {
		t.Fatalf("NextRunAt fall-back (after first) failed: %v", err)
	}
	wantNextDay := time.Date(2026, time.November, 2, 1, 30, 0, 0, nyLoc).UTC()
	if !afterFirstOccurrence.Equal(wantNextDay) {
		t.Fatalf("expected no duplicate run on fall-back day (want %s), got %s", wantNextDay, afterFirstOccurrence)
	}
}
