package main

import (
	"context"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-playground/form/v4"

	"csjhuang.net/kavita-upload-manager/internal/config"
	"csjhuang.net/kavita-upload-manager/internal/kavita"
	"csjhuang.net/kavita-upload-manager/internal/storage"
)

// application holds all shared dependencies for HTTP handlers and middleware.
type application struct {
	logger        *slog.Logger
	config        config.Config
	storage       *storage.Service
	kavita        *kavita.Client
	templateCache map[string]*template.Template
	formDecoder   *form.Decoder
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	store, err := storage.New(
		cfg.RepoDir,
		cfg.TempDir,
		cfg.AllowedExtensions,
		cfg.AllowAllExtensions,
		cfg.MaxFileSizeBytes,
	)
	if err != nil {
		logger.Error("failed to initialize storage", "error", err)
		os.Exit(1)
	}

	tmplCache, err := newTemplateCache()
	if err != nil {
		logger.Error("failed to build template cache", "error", err)
		os.Exit(1)
	}

	kavitaClient := kavita.New(cfg.KavitaURL, cfg.KavitaAPIKey, cfg.KavitaLibraryID, logger)

	app := &application{
		logger:        logger,
		config:        cfg,
		storage:       store,
		kavita:        kavitaClient,
		templateCache: tmplCache,
		formDecoder:   form.NewDecoder(),
	}

	// ReadTimeout is intentionally 0 so large multi-GB book uploads over slow
	// connections are never aborted mid-stream.
	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           app.routes(),
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	shutdownErr := make(chan error, 1)
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		sig := <-sigCh

		logger.Info("shutting down server", "signal", sig.String())
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		shutdownErr <- srv.Shutdown(ctx)
	}()

	logger.Info("starting server",
		"addr", cfg.Addr(),
		"repo_dir", store.RootDir(),
		"temp_dir", store.TempDir(),
		"auth_enabled", cfg.AuthEnabled(),
		"kavita_enabled", kavitaClient.Enabled(),
	)

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server failed", "error", err)
		os.Exit(1)
	}

	if err := <-shutdownErr; err != nil {
		logger.Error("graceful shutdown failed", "error", err)
		os.Exit(1)
	}
	logger.Info("server stopped cleanly")
}
