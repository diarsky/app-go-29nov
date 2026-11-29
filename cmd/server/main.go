package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/diarsky/app-go-29nov/internal/api"
	"github.com/diarsky/app-go-29nov/internal/config"
	"github.com/diarsky/app-go-29nov/internal/store/redis"
	"github.com/diarsky/app-go-29nov/internal/webhook"
	"github.com/diarsky/app-go-29nov/internal/whatsapp"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped with an error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	logger := newLogger(cfg.LogLevel)

	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 10*time.Second)
	redisClient, err := redis.NewClient(startupCtx, cfg.RedisURL)
	cancelStartup()
	if err != nil {
		return err
	}
	defer redisClient.Close()

	deviceStore := redis.NewStore(redisClient)
	dispatcher := webhook.NewDispatcher(cfg.WebhookURL, cfg.WebhookSecret, logger, redis.NewDeduplicator(redisClient))
	manager := whatsapp.NewManager(deviceStore, redisClient, dispatcher, logger)

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	manager.Start(rootCtx)

	server := &http.Server{
		Addr:              cfg.Address(),
		Handler:           api.NewRouter(api.RouterConfig{APIKey: cfg.APIKey, Manager: manager, Logger: logger}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() {
		logger.Info("HTTP server listening", "address", cfg.Address())
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
		}
	}()

	var serverErr error
	select {
	case <-rootCtx.Done():
		logger.Info("shutdown signal received")
	case serverErr = <-serverErrors:
		stopSignals()
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), cfg.ShutdownTimeout())
	defer cancelShutdown()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
		if serverErr == nil {
			serverErr = fmt.Errorf("shut down HTTP server: %w", err)
		}
	}
	if err := manager.Stop(shutdownCtx); err != nil && serverErr == nil {
		serverErr = err
	}
	if err := dispatcher.Close(shutdownCtx); err != nil && serverErr == nil {
		serverErr = err
	}
	if serverErr != nil {
		return serverErr
	}
	logger.Info("shutdown complete")
	return nil
}

func newLogger(level string) *slog.Logger {
	var logLevel slog.Level
	switch level {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	default:
		logLevel = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))
}
