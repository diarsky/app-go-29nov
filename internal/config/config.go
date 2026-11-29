package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Port          string
	RedisURL      string
	APIKey        string
	WebhookURL    string
	WebhookSecret string
	LogLevel      string
}

func Load() (Config, error) {
	cfg := Config{
		Port:          envOr("PORT", "8080"),
		RedisURL:      strings.TrimSpace(os.Getenv("REDIS_URL")),
		APIKey:        strings.TrimSpace(os.Getenv("API_KEY")),
		WebhookURL:    strings.TrimSpace(os.Getenv("WEBHOOK_URL")),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
		LogLevel:      strings.ToLower(envOr("LOG_LEVEL", "info")),
	}
	if cfg.RedisURL == "" {
		return Config{}, errors.New("REDIS_URL is required")
	}
	if cfg.APIKey == "" {
		return Config{}, errors.New("API_KEY is required")
	}
	if cfg.WebhookURL == "" {
		return Config{}, errors.New("WEBHOOK_URL is required")
	}
	if cfg.WebhookSecret == "" {
		return Config{}, errors.New("WEBHOOK_SECRET is required")
	}
	port, err := strconv.Atoi(cfg.Port)
	if err != nil || port < 1 || port > 65535 {
		return Config{}, errors.New("PORT must be an integer between 1 and 65535")
	}
	if cfg.LogLevel != "debug" && cfg.LogLevel != "info" && cfg.LogLevel != "warn" && cfg.LogLevel != "error" {
		return Config{}, errors.New("LOG_LEVEL must be debug, info, warn, or error")
	}
	parsed, err := url.ParseRequestURI(cfg.WebhookURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return Config{}, errors.New("WEBHOOK_URL must be an absolute HTTP(S) URL")
	}
	return cfg, nil
}

func (c Config) Address() string {
	return fmt.Sprintf(":%s", c.Port)
}

func (c Config) ShutdownTimeout() time.Duration {
	return 75 * time.Second
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
