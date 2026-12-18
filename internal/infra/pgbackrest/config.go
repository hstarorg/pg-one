package pgbackrest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	RepoKindDisk = "disk"
	RepoKindS3   = "s3"

	S3AuthEnv  = "env"
	S3AuthRole = "role"
)

var (
	stanzaPattern     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
	bucketPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionPattern     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
	endpointPattern   = regexp.MustCompile(`^[a-zA-Z0-9.:/_-]+$`)
	envVarNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{1,63}$`)

	secretKVPattern     = regexp.MustCompile(`(?i)(repo\d*-s3-key(?:-secret)?|aws_secret_access_key|aws_session_token|password|secret|token)\s*[:=]\s*([^\s'"]+|"[^"]*"|'[^']*')`)
	bearerSecretPattern = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/-]+=*`)
	agentTokenPattern   = regexp.MustCompile(`\bpga_[A-Za-z0-9_-]{8,}\b`)
	dsnPasswordPattern  = regexp.MustCompile(`(?i)(postgres(?:ql)?://[^:\s/@]+:)([^@\s]+)(@)`)
)

type RepositoryConfig struct {
	Stanza        string `json:"stanza"`
	RepoNumber    int    `json:"repoNumber"`
	Kind          string `json:"kind"`
	RetentionFull int    `json:"retentionFull"`

	// Disk repository settings (resolved on the pg-one agent host).
	RepoPath string `json:"repoPath,omitempty"`

	// S3 repository settings.
	S3Bucket     string `json:"s3Bucket,omitempty"`
	S3Region     string `json:"s3Region,omitempty"`
	S3Endpoint   string `json:"s3Endpoint,omitempty"`
	S3PathPrefix string `json:"s3PathPrefix,omitempty"`
	S3URIStyle   string `json:"s3UriStyle,omitempty"` // "host" (default) or "path"
	S3VerifyTLS  *bool  `json:"s3VerifyTls,omitempty"`
	S3AuthMode   string `json:"s3AuthMode,omitempty"` // "env" (default) or "role"
	S3KeyEnv     string `json:"s3KeyEnv,omitempty"`
	S3SecretEnv  string `json:"s3SecretEnv,omitempty"`
}

type RenderOptions struct {
	Repository RepositoryConfig
	PGDataPath string
	PGPort     int
	PGUser     string
	PGSocket   string
	LogPath    string
	SpoolPath  string
	EnvLookup  func(string) string
}

func NormalizeAndValidateRepoConfig(cfg RepositoryConfig) (RepositoryConfig, error) {
	cfg.Stanza = strings.TrimSpace(cfg.Stanza)
	if !stanzaPattern.MatchString(cfg.Stanza) {
		return cfg, errors.New("stanza must match ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$")
	}
	if cfg.RepoNumber <= 0 {
		cfg.RepoNumber = 1
	}
	if cfg.RepoNumber > 256 {
		return cfg, errors.New("repoNumber must be between 1 and 256")
	}
	if cfg.RetentionFull == 0 {
		cfg.RetentionFull = 2
	}
	if cfg.RetentionFull < 1 || cfg.RetentionFull > 99 {
		return cfg, errors.New("retentionFull must be between 1 and 99")
	}

	cfg.Kind = strings.ToLower(strings.TrimSpace(cfg.Kind))
	switch cfg.Kind {
	case RepoKindDisk:
		p, err := cleanSafeAbsPath(cfg.RepoPath, "repoPath")
		if err != nil {
			return cfg, err
		}
		cfg.RepoPath = p
		cfg.S3Bucket = ""
		cfg.S3Region = ""
		cfg.S3Endpoint = ""
		cfg.S3PathPrefix = ""
		cfg.S3URIStyle = ""
		cfg.S3AuthMode = ""
		cfg.S3KeyEnv = ""
		cfg.S3SecretEnv = ""

	case RepoKindS3:
		cfg.RepoPath = ""
		cfg.S3Bucket = strings.TrimSpace(cfg.S3Bucket)
		if !bucketPattern.MatchString(cfg.S3Bucket) {
			return cfg, errors.New("s3Bucket must be a valid S3 bucket name (3-63 lowercase letters, digits, dots, or hyphens)")
		}
		cfg.S3Region = strings.TrimSpace(cfg.S3Region)
		if !regionPattern.MatchString(cfg.S3Region) {
			return cfg, errors.New("s3Region is required and must contain only letters, digits, hyphens, or underscores")
		}
		cfg.S3PathPrefix = normalizeRepoPrefix(cfg.S3PathPrefix, cfg.Stanza)
		if strings.ContainsAny(cfg.S3PathPrefix, "\r\n\t") {
			return cfg, errors.New("s3PathPrefix contains invalid control characters")
		}

		cfg.S3Endpoint = strings.TrimSpace(cfg.S3Endpoint)
		if cfg.S3Endpoint != "" {
			cfg.S3Endpoint = strings.TrimPrefix(cfg.S3Endpoint, "https://")
			cfg.S3Endpoint = strings.TrimPrefix(cfg.S3Endpoint, "http://")
			cfg.S3Endpoint = strings.TrimRight(cfg.S3Endpoint, "/")
			if !endpointPattern.MatchString(cfg.S3Endpoint) {
				return cfg, errors.New("s3Endpoint contains unsupported characters")
			}
		}

		cfg.S3URIStyle = strings.ToLower(strings.TrimSpace(cfg.S3URIStyle))
		if cfg.S3URIStyle == "" {
			if cfg.S3Endpoint != "" {
				cfg.S3URIStyle = "path"
			} else {
				cfg.S3URIStyle = "host"
			}
		}
		if cfg.S3URIStyle != "host" && cfg.S3URIStyle != "path" {
			return cfg, errors.New("s3UriStyle must be 'host' or 'path'")
		}

		cfg.S3AuthMode = strings.ToLower(strings.TrimSpace(cfg.S3AuthMode))
		if cfg.S3AuthMode == "" {
			cfg.S3AuthMode = S3AuthEnv
		}
		switch cfg.S3AuthMode {
		case S3AuthEnv:
			cfg.S3KeyEnv = strings.TrimSpace(cfg.S3KeyEnv)
			if cfg.S3KeyEnv == "" {
				cfg.S3KeyEnv = "AWS_ACCESS_KEY_ID"
			}
			cfg.S3SecretEnv = strings.TrimSpace(cfg.S3SecretEnv)
			if cfg.S3SecretEnv == "" {
				cfg.S3SecretEnv = "AWS_SECRET_ACCESS_KEY"
			}
			if !envVarNamePattern.MatchString(cfg.S3KeyEnv) {
				return cfg, errors.New("s3KeyEnv must be a valid uppercase environment variable name")
			}
			if !envVarNamePattern.MatchString(cfg.S3SecretEnv) {
				return cfg, errors.New("s3SecretEnv must be a valid uppercase environment variable name")
			}
		case S3AuthRole:
			cfg.S3KeyEnv = ""
			cfg.S3SecretEnv = ""
		default:
			return cfg, errors.New("s3AuthMode must be 'env' or 'role'")
		}

	default:
		return cfg, errors.New("repository kind must be 'disk' or 's3'")
	}

	return cfg, nil
}

// StorageIdentityKey returns a deterministic identity string representing the
// physical repository target. Changing this identity indicates switching to a
// new repository (as opposed to updating retention settings in-place).
func StorageIdentityKey(cfg RepositoryConfig) string {
	switch strings.ToLower(strings.TrimSpace(cfg.Kind)) {
	case RepoKindDisk:
		return fmt.Sprintf("disk|%s|%s", strings.TrimSpace(cfg.Stanza), filepath.Clean(strings.TrimSpace(cfg.RepoPath)))
	case RepoKindS3:
		return fmt.Sprintf(
			"s3|%s|%s|%s|%s|%s",
			strings.TrimSpace(cfg.Stanza),
			strings.TrimSpace(cfg.S3Bucket),
			strings.TrimSpace(cfg.S3Region),
			strings.TrimSpace(cfg.S3Endpoint),
			normalizeRepoPrefix(cfg.S3PathPrefix, cfg.Stanza),
		)
	default:
		return ""
	}
}

func RenderConfig(opts RenderOptions) (string, []string, error) {
	cfg, err := NormalizeAndValidateRepoConfig(opts.Repository)
	if err != nil {
		return "", nil, err
	}
	pgDataPath, err := cleanSafeAbsPath(opts.PGDataPath, "pgDataPath")
	if err != nil {
		return "", nil, err
	}
	if opts.PGPort < 0 || opts.PGPort > 65535 {
		return "", nil, errors.New("pgPort must be between 1 and 65535")
	}
	if strings.ContainsAny(opts.PGUser, "\r\n") || strings.ContainsAny(opts.PGSocket, "\r\n") {
		return "", nil, errors.New("pg connection options contain invalid newline characters")
	}

	envLookup := opts.EnvLookup
	if envLookup == nil {
		envLookup = os.Getenv
	}

	var secrets []string
	var b strings.Builder
	repoPrefix := fmt.Sprintf("repo%d", cfg.RepoNumber)

	b.WriteString("[global]\n")
	b.WriteString("process-max=2\n")
	b.WriteString("start-fast=y\n")
	b.WriteString("archive-check=y\n")
	b.WriteString("log-level-console=warn\n")
	b.WriteString("log-level-stderr=warn\n")
	if strings.TrimSpace(opts.LogPath) != "" {
		logPath, pathErr := cleanSafeAbsPath(opts.LogPath, "logPath")
		if pathErr != nil {
			return "", nil, pathErr
		}
		b.WriteString(fmt.Sprintf("log-path=%s\n", logPath))
		b.WriteString("log-level-file=info\n")
	} else {
		b.WriteString("log-level-file=off\n")
	}
	if strings.TrimSpace(opts.SpoolPath) != "" {
		spoolPath, pathErr := cleanSafeAbsPath(opts.SpoolPath, "spoolPath")
		if pathErr != nil {
			return "", nil, pathErr
		}
		b.WriteString(fmt.Sprintf("spool-path=%s\n", spoolPath))
	}

	b.WriteString(fmt.Sprintf("%s-retention-full=%d\n", repoPrefix, cfg.RetentionFull))
	b.WriteString(fmt.Sprintf("%s-retention-full-type=count\n", repoPrefix))

	switch cfg.Kind {
	case RepoKindDisk:
		b.WriteString(fmt.Sprintf("%s-type=posix\n", repoPrefix))
		b.WriteString(fmt.Sprintf("%s-path=%s\n", repoPrefix, cfg.RepoPath))

	case RepoKindS3:
		b.WriteString(fmt.Sprintf("%s-type=s3\n", repoPrefix))
		b.WriteString(fmt.Sprintf("%s-path=%s\n", repoPrefix, cfg.S3PathPrefix))
		b.WriteString(fmt.Sprintf("%s-s3-bucket=%s\n", repoPrefix, cfg.S3Bucket))
		b.WriteString(fmt.Sprintf("%s-s3-region=%s\n", repoPrefix, cfg.S3Region))
		if cfg.S3Endpoint != "" {
			b.WriteString(fmt.Sprintf("%s-s3-endpoint=%s\n", repoPrefix, cfg.S3Endpoint))
		}
		b.WriteString(fmt.Sprintf("%s-s3-uri-style=%s\n", repoPrefix, cfg.S3URIStyle))
		verifyTLS := true
		if cfg.S3VerifyTLS != nil {
			verifyTLS = *cfg.S3VerifyTLS
		}
		if verifyTLS {
			b.WriteString(fmt.Sprintf("%s-storage-verify-tls=y\n", repoPrefix))
		} else {
			b.WriteString(fmt.Sprintf("%s-storage-verify-tls=n\n", repoPrefix))
		}

		switch cfg.S3AuthMode {
		case S3AuthRole:
			b.WriteString(fmt.Sprintf("%s-s3-key-type=auto\n", repoPrefix))
		case S3AuthEnv:
			accessKey := strings.TrimSpace(envLookup(cfg.S3KeyEnv))
			secretKey := strings.TrimSpace(envLookup(cfg.S3SecretEnv))
			if accessKey == "" || secretKey == "" {
				return "", nil, fmt.Errorf("agent host missing required S3 credentials in environment (%s / %s)", cfg.S3KeyEnv, cfg.S3SecretEnv)
			}
			if strings.ContainsAny(accessKey, "\r\n") || strings.ContainsAny(secretKey, "\r\n") {
				return "", nil, errors.New("S3 environment credentials contain invalid newline characters")
			}
			secrets = append(secrets, accessKey, secretKey)
			b.WriteString(fmt.Sprintf("%s-s3-key-type=shared\n", repoPrefix))
			b.WriteString(fmt.Sprintf("%s-s3-key=%s\n", repoPrefix, accessKey))
			b.WriteString(fmt.Sprintf("%s-s3-key-secret=%s\n", repoPrefix, secretKey))
			if sessionToken := strings.TrimSpace(envLookup("AWS_SESSION_TOKEN")); sessionToken != "" && !strings.ContainsAny(sessionToken, "\r\n") {
				secrets = append(secrets, sessionToken)
				b.WriteString(fmt.Sprintf("%s-s3-token=%s\n", repoPrefix, sessionToken))
			}
		}
	}

	b.WriteString("\n")
	b.WriteString(fmt.Sprintf("[%s]\n", cfg.Stanza))
	b.WriteString(fmt.Sprintf("pg1-path=%s\n", pgDataPath))
	if opts.PGPort > 0 {
		b.WriteString(fmt.Sprintf("pg1-port=%d\n", opts.PGPort))
	}
	if strings.TrimSpace(opts.PGUser) != "" {
		b.WriteString(fmt.Sprintf("pg1-user=%s\n", strings.TrimSpace(opts.PGUser)))
	}
	if strings.TrimSpace(opts.PGSocket) != "" {
		socketPath, pathErr := cleanSafeAbsPath(opts.PGSocket, "pgSocket")
		if pathErr != nil {
			return "", nil, pathErr
		}
		b.WriteString(fmt.Sprintf("pg1-socket-path=%s\n", socketPath))
	}

	return b.String(), secrets, nil
}

func WriteConfigFile(path string, opts RenderOptions) ([]string, error) {
	rendered, secrets, err := RenderConfig(opts)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create pgbackrest config directory: %w", err)
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(rendered), 0o600); err != nil {
		return nil, fmt.Errorf("write pgbackrest config: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("chmod pgbackrest config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("commit pgbackrest config: %w", err)
	}
	return secrets, nil
}

func RedactOutput(raw string, extraSecrets ...string) string {
	out := strings.TrimSpace(raw)
	if out == "" {
		return ""
	}
	for _, secret := range extraSecrets {
		s := strings.TrimSpace(secret)
		if len(s) >= 4 {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	out = dsnPasswordPattern.ReplaceAllString(out, "${1}[REDACTED]${3}")
	out = bearerSecretPattern.ReplaceAllString(out, "Bearer [REDACTED]")
	out = agentTokenPattern.ReplaceAllString(out, "pga_[REDACTED]")
	out = secretKVPattern.ReplaceAllString(out, "${1}=[REDACTED]")
	const maxLen = 2000
	if len(out) > maxLen {
		out = out[:maxLen] + "...(truncated)"
	}
	return out
}

func cleanSafeAbsPath(raw, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", fmt.Errorf("%s contains invalid control characters", field)
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%s must be an absolute path on the database host", field)
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "/" {
		return "", fmt.Errorf("%s must not be the root filesystem '/'", field)
	}
	return cleaned, nil
}

func normalizeRepoPrefix(prefix, stanza string) string {
	trimmed := strings.TrimSpace(prefix)
	if trimmed == "" {
		trimmed = "/pgbackrest/" + stanza
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "." || cleaned == "/" {
		return "/pgbackrest"
	}
	return cleaned
}
