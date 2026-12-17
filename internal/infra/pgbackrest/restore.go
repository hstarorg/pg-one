package pgbackrest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var physicalBackupLabel = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}F(_[0-9]{8}-[0-9]{6}[DI])?$`)

// restoreDrill creates and tests an isolated cluster without opening a TCP listener.
func (a *Agent) restoreDrill(ctx context.Context, configPath string, job claimedJobPayload, secrets []string) error {
	if !physicalBackupLabel.MatchString(job.BackupLabel) {
		return errors.New("invalid pgBackRest backup label")
	}
	work, err := filepath.EvalSymlinks(a.cfg.WorkDir)
	if err != nil {
		return err
	}
	liveData, err := filepath.EvalSymlinks(a.cfg.PGDataPath)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(liveData, work)
	if err != nil {
		return err
	}
	if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("restore drill work directory must be outside live PGDATA")
	}
	if strings.ContainsAny(work, ",\r\n") {
		return errors.New("restore drill work directory cannot contain commas or newlines")
	}

	drill, err := os.MkdirTemp(work, "restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(drill)
	dataDir := filepath.Join(drill, "data")
	tablespaces := filepath.Join(drill, "tablespaces")
	if err := os.Mkdir(tablespaces, 0o700); err != nil {
		return err
	}

	args := baseStanzaArgs(configPath, job.Repository.Stanza, job.Repository.RepoNumber)
	args = append(args, "--pg1-path="+dataDir, "--tablespace-map-all="+tablespaces,
		"--set="+job.BackupLabel, "--type=immediate", "--target-action=promote", "--archive-mode=off", "restore")
	out, stderr, _, err := a.runner.execRaw(ctx, secrets, args...)
	if err != nil {
		return fmt.Errorf("restore backup: %s", RedactOutput(firstNonEmpty(stderr, out, err.Error()), secrets...))
	}

	return a.verifyRestoredCluster(ctx, drill, dataDir, a.runner.BinaryPath, configPath, job.Repository)
}

func (a *Agent) verifyRestoredCluster(ctx context.Context, drill, dataDir, binary, configPath string, repo RepositoryConfig) error {
	// Supply a fresh configuration and remove ALTER SYSTEM settings from the scratch copy.
	if err := os.Remove(filepath.Join(dataDir, "postgresql.auto.conf")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	hba := filepath.Join(drill, "pg_hba.conf")
	if err := os.WriteFile(hba, []byte("local all all trust\n"), 0o600); err != nil {
		return err
	}
	command := []string{binary}
	command = append(command, baseStanzaArgs(configPath, repo.Stanza, repo.RepoNumber)...)
	command = append(command, "--pg1-path="+dataDir)
	for i, arg := range command {
		command[i] = shellValue(strings.ReplaceAll(arg, "%", "%%"))
	}
	archiveGet := strings.Join(command, " ") + ` archive-get %f "%p"`
	conf := filepath.Join(drill, "postgresql.conf")
	if err := os.WriteFile(conf, []byte(
		"archive_mode = off\n"+
			"listen_addresses = ''\n"+
			"port = 5432\n"+
			"unix_socket_permissions = 0700\n"+
			"unix_socket_directories = "+postgresConfigValue(drill)+"\n"+
			"hba_file = "+postgresConfigValue(hba)+"\n"+
			"restore_command = "+postgresConfigValue(archiveGet)+"\n"+
			"recovery_target = 'immediate'\n"+
			"recovery_target_action = 'promote'\n",
	), 0o600); err != nil {
		return err
	}

	logPath := filepath.Join(drill, "postgres.log")
	log, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer log.Close()
	proc := exec.Command("postgres", "-D", dataDir, "-c", "config_file="+conf)
	proc.Stdout, proc.Stderr = log, log
	if err := proc.Start(); err != nil {
		return fmt.Errorf("start isolated PostgreSQL: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = proc.Wait()
		close(exited)
	}()
	defer func() {
		_ = proc.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = proc.Process.Kill()
			<-exited
		}
	}()

	waitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	pgUser := firstNonEmpty(a.cfg.PGUser, "postgres")
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		out, err := exec.CommandContext(waitCtx, "psql", "-XAt", "-h", drill, "-p", "5432", "-U", pgUser,
			"-d", "postgres", "-c", "SELECT NOT pg_is_in_recovery()").Output()
		if err == nil && strings.TrimSpace(string(out)) == "t" {
			return nil
		}
		select {
		case <-exited:
			readLog, err := os.Open(logPath)
			if err != nil {
				return fmt.Errorf("isolated PostgreSQL exited before verification: %w", err)
			}
			defer readLog.Close()
			detail, _ := io.ReadAll(io.LimitReader(readLog, 4096))
			return fmt.Errorf("isolated PostgreSQL exited before verification: %s", string(detail))
		case <-waitCtx.Done():
			return fmt.Errorf("verify isolated PostgreSQL: %w", waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func shellValue(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func postgresConfigValue(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
