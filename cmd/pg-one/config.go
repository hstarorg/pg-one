package main

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/hstarorg/pg-one/internal/infra/secretbox"
)

type config struct {
	addr         string
	databasePath string
	publicOrigin string
	secretKey    []byte
}

func readConfig() (config, error) {
	addr := os.Getenv("PGONE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:5000"
	}
	dataDir := os.Getenv("PGONE_DATA_DIR")
	if dataDir == "" {
		dataDir = ".pg-one"
	}
	publicOrigin := strings.TrimSuffix(os.Getenv("PGONE_PUBLIC_ORIGIN"), "/")
	if publicOrigin != "" {
		u, err := url.Parse(publicOrigin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return config{}, errors.New("PGONE_PUBLIC_ORIGIN must be an HTTP or HTTPS origin")
		}
	}
	secretKey, err := secretbox.ParseOrLoadKey(os.Getenv("PGONE_SECRET_KEY"), dataDir)
	if err != nil {
		return config{}, err
	}
	return config{
		addr:         addr,
		databasePath: filepath.Join(dataDir, "pg-one.sqlite"),
		publicOrigin: publicOrigin,
		secretKey:    secretKey,
	}, nil
}
