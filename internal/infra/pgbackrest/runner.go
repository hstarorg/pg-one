package pgbackrest

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	BackupTypeFull = "full"
	BackupTypeDiff = "diff"
	BackupTypeIncr = "incr"
)

var (
	sysIDPattern   = regexp.MustCompile(`(?i)Database system identifier:\s*([0-9]+)`)
	versionPattern = regexp.MustCompile(`(?i)pgBackRest\s+([0-9]+\.[0-9]+(?:\.[0-9a-zA-Z.-]+)?)`)
)

type ObservedBackupSet struct {
	Label         string `json:"label"`
	BackupType    string `json:"backupType"` // "full" | "diff" | "incr"
	ParentLabel   string `json:"parentLabel,omitempty"`
	StartedAtMs   int64  `json:"startedAtMs"`
	StoppedAtMs   int64  `json:"stoppedAtMs"`
	SizeBytes     int64  `json:"sizeBytes"`
	RepoSizeBytes int64  `json:"repoSizeBytes"`
	ArchiveStart  string `json:"archiveStart,omitempty"`
	ArchiveStop   string `json:"archiveStop,omitempty"`
	Error         bool   `json:"error"`
}

type StanzaSnapshot struct {
	Stanza        string              `json:"stanza"`
	StatusCode    int                 `json:"statusCode"`
	StatusMessage string              `json:"statusMessage"`
	Cipher        string              `json:"cipher,omitempty"`
	PGVersion     int                 `json:"pgVersion,omitempty"`
	PGSystemID    string              `json:"pgSystemId,omitempty"`
	ArchiveMin    string              `json:"archiveMin,omitempty"`
	ArchiveMax    string              `json:"archiveMax,omitempty"`
	Backups       []ObservedBackupSet `json:"backups"`
}

type CommandFailure struct {
	Stage    string
	ExitCode int
	Summary  string
}

func (e *CommandFailure) Error() string {
	if e.ExitCode != 0 {
		return fmt.Sprintf("%s failed (exit %d): %s", e.Stage, e.ExitCode, e.Summary)
	}
	return fmt.Sprintf("%s failed: %s", e.Stage, e.Summary)
}

type Runner struct {
	BinaryPath        string
	ControldataBinary string
}

func NewRunner(binaryPath string) *Runner {
	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "pgbackrest"
	}
	return &Runner{
		BinaryPath:        bin,
		ControldataBinary: "pg_controldata",
	}
}

func (r *Runner) Version(ctx context.Context) (string, error) {
	stdout, stderr, exitCode, err := r.execRaw(ctx, nil, "version")
	if err != nil {
		msg := RedactOutput(firstNonEmpty(stderr, stdout, err.Error()))
		return "", &CommandFailure{Stage: "version", ExitCode: exitCode, Summary: msg}
	}
	combined := strings.TrimSpace(firstNonEmpty(stdout, stderr))
	if m := versionPattern.FindStringSubmatch(combined); len(m) == 2 {
		return m[1], nil
	}
	return RedactOutput(combined), nil
}

func (r *Runner) StanzaCreate(ctx context.Context, configPath, stanza string, secrets ...string) error {
	args := append(baseStanzaArgs(configPath, stanza, 0), "stanza-create")
	stdout, stderr, exitCode, err := r.execRaw(ctx, secrets, args...)
	if err != nil {
		return &CommandFailure{
			Stage:    "stanza_create",
			ExitCode: exitCode,
			Summary:  RedactOutput(firstNonEmpty(stderr, stdout, err.Error()), secrets...),
		}
	}
	return nil
}

func (r *Runner) Check(ctx context.Context, configPath, stanza string, secrets ...string) error {
	args := append(baseStanzaArgs(configPath, stanza, 0), "check")
	stdout, stderr, exitCode, err := r.execRaw(ctx, secrets, args...)
	if err != nil {
		return &CommandFailure{
			Stage:    "archive_check",
			ExitCode: exitCode,
			Summary:  RedactOutput(firstNonEmpty(stderr, stdout, err.Error()), secrets...),
		}
	}
	return nil
}

func (r *Runner) Backup(ctx context.Context, configPath, stanza string, repoNumber int, backupType string, secrets ...string) error {
	bt := strings.ToLower(strings.TrimSpace(backupType))
	if bt != BackupTypeFull && bt != BackupTypeDiff {
		return fmt.Errorf("unsupported backup type %q (must be 'full' or 'diff')", backupType)
	}
	args := baseStanzaArgs(configPath, stanza, repoNumber)
	args = append(args, "--type="+bt, "backup")
	stdout, stderr, exitCode, err := r.execRaw(ctx, secrets, args...)
	if err != nil {
		return &CommandFailure{
			Stage:    "backup",
			ExitCode: exitCode,
			Summary:  RedactOutput(firstNonEmpty(stderr, stdout, err.Error()), secrets...),
		}
	}
	return nil
}

func (r *Runner) Info(ctx context.Context, configPath, stanza string, repoNumber int, secrets ...string) (*StanzaSnapshot, error) {
	args := baseStanzaArgs(configPath, stanza, repoNumber)
	args = append(args, "--output=json", "info")
	stdout, stderr, exitCode, err := r.execRaw(ctx, secrets, args...)
	if err != nil {
		return nil, &CommandFailure{
			Stage:    "info",
			ExitCode: exitCode,
			Summary:  RedactOutput(firstNonEmpty(stderr, stdout, err.Error()), secrets...),
		}
	}
	snap, parseErr := ParseInfoJSON([]byte(stdout), stanza)
	if parseErr != nil {
		return nil, &CommandFailure{
			Stage:    "info_parse",
			ExitCode: 0,
			Summary:  RedactOutput(parseErr.Error(), secrets...),
		}
	}
	return snap, nil
}

func (r *Runner) ReadSystemIdentifier(ctx context.Context, pgDataPath string) (string, error) {
	cleanPath, err := cleanSafeAbsPath(pgDataPath, "pgDataPath")
	if err != nil {
		return "", err
	}

	// Fast path: read the first 8 bytes of global/pg_control directly in pure Go
	// (PostgreSQL ControlFileData always begins with uint64 system_identifier in host endianness).
	controlFile := filepath.Join(cleanPath, "global", "pg_control")
	if raw, readErr := os.ReadFile(controlFile); readErr == nil && len(raw) >= 8 {
		sysID := binary.LittleEndian.Uint64(raw[:8])
		if sysID > 0 {
			return strconv.FormatUint(sysID, 10), nil
		}
	}

	// Fallback: invoke pg_controldata -D <pgDataPath> if available.
	ctrlBin := strings.TrimSpace(r.ControldataBinary)
	if ctrlBin == "" {
		ctrlBin = "pg_controldata"
	}
	cmd := exec.CommandContext(ctx, ctrlBin, "-D", cleanPath)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if runErr := cmd.Run(); runErr == nil {
		if m := sysIDPattern.FindStringSubmatch(out.String()); len(m) == 2 {
			return m[1], nil
		}
	}

	return "", fmt.Errorf("unable to determine PostgreSQL system_identifier from %s (missing global/pg_control)", cleanPath)
}

func (r *Runner) execRaw(ctx context.Context, secrets []string, args ...string) (string, string, int, error) {
	bin := strings.TrimSpace(r.BinaryPath)
	if bin == "" {
		bin = "pgbackrest"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	_ = secrets
	return stdout.String(), stderr.String(), exitCode, err
}

func baseStanzaArgs(configPath, stanza string, repoNumber int) []string {
	args := []string{
		"--config=" + configPath,
		"--stanza=" + stanza,
	}
	if repoNumber > 0 {
		args = append(args, fmt.Sprintf("--repo=%d", repoNumber))
	}
	return args
}

type rawStanzaEntry struct {
	Name   string `json:"name"`
	Cipher string `json:"cipher"`
	Status struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"status"`
	DB []struct {
		ID       int         `json:"id"`
		SystemID uint64      `json:"system-id"`
		Version  json.Number `json:"version"`
	} `json:"db"`
	Archive []struct {
		ID  string `json:"id"`
		Min string `json:"min"`
		Max string `json:"max"`
	} `json:"archive"`
	Backup []struct {
		Label string   `json:"label"`
		Type  string   `json:"type"`
		Prior string   `json:"prior"`
		Error *bool    `json:"error"`
		Ref   []string `json:"reference"`
		Time  struct {
			Start int64 `json:"start"`
			Stop  int64 `json:"stop"`
		} `json:"timestamp"`
		Info struct {
			Size       int64 `json:"size"`
			Repository struct {
				Size  int64 `json:"size"`
				Delta int64 `json:"delta"`
			} `json:"repository"`
		} `json:"info"`
		Archive struct {
			Start string `json:"start"`
			Stop  string `json:"stop"`
		} `json:"archive"`
	} `json:"backup"`
}

func ParseInfoJSON(raw []byte, expectedStanza string) (*StanzaSnapshot, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty pgbackrest info JSON output")
	}
	var entries []rawStanzaEntry
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return nil, fmt.Errorf("decode pgbackrest info JSON: %w", err)
	}
	if len(entries) == 0 {
		return &StanzaSnapshot{
			Stanza:        expectedStanza,
			StatusCode:    1,
			StatusMessage: "missing stanza data",
			Backups:       []ObservedBackupSet{},
		}, nil
	}

	selected := entries[0]
	for _, entry := range entries {
		if expectedStanza != "" && entry.Name == expectedStanza {
			selected = entry
			break
		}
	}

	snap := &StanzaSnapshot{
		Stanza:        selected.Name,
		StatusCode:    selected.Status.Code,
		StatusMessage: selected.Status.Message,
		Cipher:        selected.Cipher,
		Backups:       make([]ObservedBackupSet, 0, len(selected.Backup)),
	}
	if len(selected.DB) > 0 {
		latestDB := selected.DB[len(selected.DB)-1]
		snap.PGVersion = pgVersionNumber(latestDB.Version)
		if latestDB.SystemID > 0 {
			snap.PGSystemID = strconv.FormatUint(latestDB.SystemID, 10)
		}
	}
	if len(selected.Archive) > 0 {
		latestArch := selected.Archive[len(selected.Archive)-1]
		snap.ArchiveMin = latestArch.Min
		snap.ArchiveMax = latestArch.Max
	}

	for _, b := range selected.Backup {
		bt := strings.ToLower(strings.TrimSpace(b.Type))
		if bt != BackupTypeFull && bt != BackupTypeDiff && bt != BackupTypeIncr {
			bt = BackupTypeFull
		}
		hasErr := false
		if b.Error != nil {
			hasErr = *b.Error
		}
		repoSize := b.Info.Repository.Delta
		if repoSize <= 0 {
			repoSize = b.Info.Repository.Size
		}
		parent := strings.TrimSpace(b.Prior)
		if parent == "" && len(b.Ref) > 0 {
			parent = strings.TrimSpace(b.Ref[len(b.Ref)-1])
		}
		snap.Backups = append(snap.Backups, ObservedBackupSet{
			Label:         strings.TrimSpace(b.Label),
			BackupType:    bt,
			ParentLabel:   parent,
			StartedAtMs:   b.Time.Start * 1000,
			StoppedAtMs:   b.Time.Stop * 1000,
			SizeBytes:     b.Info.Size,
			RepoSizeBytes: repoSize,
			ArchiveStart:  strings.TrimSpace(b.Archive.Start),
			ArchiveStop:   strings.TrimSpace(b.Archive.Stop),
			Error:         hasErr,
		})
	}

	return snap, nil
}

func pgVersionNumber(version json.Number) int {
	majorText, minorText, _ := strings.Cut(version.String(), ".")
	major, err := strconv.Atoi(majorText)
	if err != nil || major <= 0 {
		return 0
	}
	if major >= 10000 {
		return major
	}
	if major < 10 {
		minor, _ := strconv.Atoi(minorText)
		return major*10000 + minor*100
	}
	return major * 10000
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
