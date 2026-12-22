// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	masterKeySize                    = 32
	defaultPort                      = "8080"
	defaultSyncGlobalConcurrency     = 3
	defaultSyncPerAccountConcurrency = 2
	defaultSSHMaxSessions            = 20
	defaultSSHIdleTimeout            = 30 * time.Minute
)

// Config holds validated runtime configuration loaded from environment variables.
type Config struct {
	Port                      string
	DatabaseURL               string
	MasterKey                 []byte
	InitAdminUser             string
	InitAdminPassword         string
	SyncGlobalConcurrency     int
	SyncPerAccountConcurrency int
	SSHMaxSessions            int
	SSHIdleTimeout            time.Duration
}

// Load parses and validates required and optional configuration from environment variables.
func Load() (Config, error) {
	masterKey, err := parseMasterKey(os.Getenv("CLOUDEX_MASTER_KEY"))
	if err != nil {
		return Config{}, err
	}

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		return Config{}, errors.New("DATABASE_URL is required and cannot be empty")
	}

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = defaultPort
	}

	syncGlobal, err := parsePositiveIntEnv(defaultSyncGlobalConcurrency, "CLOUDEX_SYNC_GLOBAL_CONCURRENCY", "SYNC_GLOBAL_CONCURRENCY")
	if err != nil {
		return Config{}, err
	}

	syncPerAccount, err := parsePositiveIntEnv(defaultSyncPerAccountConcurrency, "CLOUDEX_SYNC_PER_ACCOUNT_CONCURRENCY", "SYNC_PER_ACCOUNT_CONCURRENCY")
	if err != nil {
		return Config{}, err
	}

	sshMaxSessions, err := parsePositiveIntEnv(defaultSSHMaxSessions, "CLOUDEX_SSH_MAX_SESSIONS", "SSH_MAX_SESSIONS")
	if err != nil {
		return Config{}, err
	}

	sshIdleTimeout, err := parsePositiveDurationEnv(defaultSSHIdleTimeout, "CLOUDEX_SSH_IDLE_TIMEOUT", "SSH_IDLE_TIMEOUT")
	if err != nil {
		return Config{}, err
	}

	return Config{
		Port:                      port,
		DatabaseURL:               dbURL,
		MasterKey:                 masterKey,
		InitAdminUser:             strings.TrimSpace(os.Getenv("CLOUDEX_INIT_ADMIN_USER")),
		InitAdminPassword:         os.Getenv("CLOUDEX_INIT_ADMIN_PASSWORD"),
		SyncGlobalConcurrency:     syncGlobal,
		SyncPerAccountConcurrency: syncPerAccount,
		SSHMaxSessions:            sshMaxSessions,
		SSHIdleTimeout:            sshIdleTimeout,
	}, nil
}

func parseMasterKey(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("CLOUDEX_MASTER_KEY is required (provide 64 hex chars or 44 base64 chars encoding 32 bytes; e.g. `openssl rand -hex 32`)")
	}

	if len(trimmed) == hex.EncodedLen(masterKeySize) {
		decoded, err := hex.DecodeString(trimmed)
		if err == nil && len(decoded) == masterKeySize {
			return decoded, nil
		}
	}

	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("CLOUDEX_MASTER_KEY must be a valid 32-byte key (64 hex chars or 44 standard base64 chars), invalid length or encoding")
	}
	if len(decoded) != masterKeySize {
		return nil, fmt.Errorf("CLOUDEX_MASTER_KEY must decode to exactly %d bytes (length got %d bytes)", masterKeySize, len(decoded))
	}
	return decoded, nil
}

func firstNonEmptyEnv(names ...string) (string, string) {
	for _, name := range names {
		if val := strings.TrimSpace(os.Getenv(name)); val != "" {
			return name, val
		}
	}
	return "", ""
}

func parsePositiveIntEnv(defaultVal int, names ...string) (int, error) {
	name, raw := firstNonEmptyEnv(names...)
	if raw == "" {
		return defaultVal, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return v, nil
}

func parsePositiveDurationEnv(defaultVal time.Duration, names ...string) (time.Duration, error) {
	name, raw := firstNonEmptyEnv(names...)
	if raw == "" {
		return defaultVal, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration", name)
	}
	return d, nil
}
