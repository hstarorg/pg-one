package main

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type config struct {
	addr         string
	databasePath string
	publicOrigin string
	setupToken   string
}

func readConfig() (config, error) {
	addr := os.Getenv("PGONE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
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
	setupToken := os.Getenv("PGONE_SETUP_TOKEN")
	if setupToken != "" && len(setupToken) < 24 {
		return config{}, errors.New("PGONE_SETUP_TOKEN must be at least 24 characters")
	}
	return config{
		addr: addr, databasePath: filepath.Join(dataDir, "pg-one.sqlite"),
		publicOrigin: publicOrigin, setupToken: setupToken,
	}, nil
}
