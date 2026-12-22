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

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/api"
	"github.com/oswald/cloudex/internal/audit"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/config"
	"github.com/oswald/cloudex/internal/crypto"
	"github.com/oswald/cloudex/internal/db"
	"github.com/oswald/cloudex/internal/monitor"
	"github.com/oswald/cloudex/internal/sshproxy"
	"github.com/oswald/cloudex/internal/syncer"
	"github.com/oswald/cloudex/web"
)

const (
	startupTimeout      = 45 * time.Second
	shutdownTimeout     = 20 * time.Second
	migrateMaxAttempts  = 10
	migrateRetryBackoff = 1 * time.Second
)

type appComponents struct {
	router               http.Handler
	syncEngine           *syncer.Engine
	vmHandler  *api.VMHandler
	sshManager *sshproxy.Manager
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	if err := run(logger); err != nil {
		logger.Error("cloudex exited with error", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	startupCtx, startupCancel := context.WithTimeout(ctx, startupTimeout)
	defer startupCancel()

	if err := migrateWithRetry(startupCtx, cfg.DatabaseURL, logger); err != nil {
		return err
	}

	pool, err := db.Open(startupCtx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open database pool: %w", err)
	}
	defer pool.Close()

	if err := auth.EnsureInitAdmin(startupCtx, pool, cfg.InitAdminUser, cfg.InitAdminPassword); err != nil {
		return fmt.Errorf("ensure initial admin: %w", err)
	}

	app, err := assembleApp(pool, cfg, web.DistFS)
	if err != nil {
		return err
	}

	app.syncEngine.Start(ctx)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           app.router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	serverErrCh := make(chan error, 1)
	go func() {
		logger.Info("cloudex server listening",
			"addr", srv.Addr,
			"sync_global_concurrency", cfg.SyncGlobalConcurrency,
			"sync_per_account_concurrency", cfg.SyncPerAccountConcurrency,
			"ssh_max_sessions", cfg.SSHMaxSessions,
			"ssh_idle_timeout", cfg.SSHIdleTimeout.String(),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrCh <- err
			return
		}
		serverErrCh <- nil
	}()

	var serveErr error
	select {
	case serveErr = <-serverErrCh:
		stop()
	case <-ctx.Done():
		stop()
		logger.Info("shutdown signal received, draining services")
	}

	shutdownApp(logger, srv, app)

	if serveErr == nil {
		select {
		case err := <-serverErrCh:
			serveErr = err
		default:
		}
	}
	if serveErr != nil {
		return fmt.Errorf("http server: %w", serveErr)
	}

	logger.Info("cloudex shutdown complete")
	return nil
}

func migrateWithRetry(ctx context.Context, databaseURL string, logger *slog.Logger) error {
	var lastErr error
	for attempt := 1; attempt <= migrateMaxAttempts; attempt++ {
		if err := db.Migrate(ctx, databaseURL); err == nil {
			if attempt > 1 {
				logger.Info("database migrations applied after retry", "attempts", attempt)
			}
			return nil
		} else {
			lastErr = err
		}

		if attempt == migrateMaxAttempts {
			break
		}

		logger.Warn("database not ready for migrations, retrying", "attempt", attempt, "max_attempts", migrateMaxAttempts)
		timer := time.NewTimer(migrateRetryBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("migrate database canceled: %w", ctx.Err())
		case <-timer.C:
		}
	}
	return fmt.Errorf("migrate database: %w", lastErr)
}

func assembleApp(pool *pgxpool.Pool, cfg config.Config, spaFS fs.FS) (*appComponents, error) {
	cipher, err := crypto.NewCipher(cfg.MasterKey)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}

	tokens, err := auth.NewTokenManager(cipher)
	if err != nil {
		return nil, fmt.Errorf("init token manager: %w", err)
	}

	authStore := auth.NewPGAuthStore(pool)
	authMW := auth.NewMiddlewareWithStore(tokens, authStore)
	authorizer := auth.NewPGAuthorizer(pool)
	auditRecorder := audit.NewPGRecorder(pool)
	cloudFactory := cloud.NewCloudmuxFactory()

	syncEngine := syncer.NewPGEngine(pool, cloudFactory, cipher, syncer.EngineConfig{
		GlobalConcurrency:     cfg.SyncGlobalConcurrency,
		PerAccountConcurrency: cfg.SyncPerAccountConcurrency,
	})
	monitorSvc := monitor.NewServiceWithOptions(cloudFactory, monitor.ServiceOptions{
		Limiter: syncEngine.Limiter(),
	})
	sshManager := sshproxy.NewManager(cfg.SSHMaxSessions, cfg.SSHIdleTimeout)

	authHandler := api.NewAuthHandler(authStore, tokens, authorizer, auditRecorder)
	accountHandler := api.NewAccountHandler(api.NewPGAccountStore(pool), cipher, cloudFactory, syncEngine, authorizer, auditRecorder)
	userHandler := api.NewUserHandler(api.NewPGUserStore(pool), auditRecorder)
	vmStore := api.NewPGVMStore(pool)
	vmHandler := api.NewVMHandler(vmStore, cipher, cloudFactory, syncEngine, authorizer, auditRecorder)
	resourceHandler := api.NewResourceHandler(api.NewPGResourceStore(pool), cipher, cloudFactory, syncEngine, authorizer, auditRecorder)
	metadataHandler := api.NewMetadataHandler(api.NewPGMetadataStore(pool), cipher, cloudFactory, syncEngine.Limiter(), authorizer)
	monitorHandler := api.NewMonitorHandler(api.NewPGVMStore(pool), cipher, monitorSvc, authorizer)
	vaultHandler := api.NewVaultHandler(api.NewPGVaultStore(pool), cipher, authorizer, auditRecorder)
	sshHandler := api.NewSSHHandler(api.NewPGSSHStore(pool), cipher, sshManager, authorizer, auditRecorder)

	var healthCheck func(context.Context) error
	if pool != nil {
		healthCheck = func(ctx context.Context) error {
			return pool.Ping(ctx)
		}
	}

	router := api.NewRouter(api.RouterDeps{
		AuthMiddleware:       authMW,
		AuthHandler:          authHandler,
		AccountHandler:       accountHandler,
		UserHandler:          userHandler,
		VMHandler:            vmHandler,
		MonitorHandler:       monitorHandler,
		ResourceHandler: resourceHandler,
		MetadataHandler: metadataHandler,
		VaultHandler:         vaultHandler,
		SSHHandler:           sshHandler,
		HealthCheck:          healthCheck,
		SPAFallback:          web.SPAHandler(spaFS),
	})

	return &appComponents{
		router:               router,
		syncEngine:           syncEngine,
		vmHandler:  vmHandler,
		sshManager: sshManager,
	}, nil
}

func shutdownApp(logger *slog.Logger, srv *http.Server, app *appComponents) {
	if app == nil {
		return
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if app.sshManager != nil {
		if err := app.sshManager.Shutdown(shutdownCtx); err != nil {
			logger.Warn("ssh manager shutdown incomplete", "error", err)
		}
	}
	if srv != nil {
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Warn("http server shutdown incomplete", "error", err)
		}
	}
	if app.vmHandler != nil {
		if err := app.vmHandler.Shutdown(shutdownCtx); err != nil {
			logger.Warn("vm handler shutdown incomplete", "error", err)
		}
	}
	if app.syncEngine != nil {
		if err := app.syncEngine.Shutdown(shutdownCtx); err != nil {
			logger.Warn("sync engine shutdown incomplete", "error", err)
		}
	}
}
