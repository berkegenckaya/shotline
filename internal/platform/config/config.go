// Package config loads service configuration from environment variables.
//
// Every service reads its settings once at startup and fails fast if anything
// required is missing, so a misconfigured deploy never starts serving traffic.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"
)

// Config holds settings shared by all shotline services.
type Config struct {
	ServiceName string
	HTTPAddr    string
	LogLevel    slog.Level

	DatabaseURL string

	GCPProjectID string

	// LiveTokenSecret signs watch tokens. Every instance of a service must
	// share it, or a token issued by one is rejected by another.
	LiveTokenSecret string

	ShutdownTimeout time.Duration
}

// Load reads configuration from the environment.
// serviceName is used in logs and traces (e.g. "ingest-api").
func Load(serviceName string) (Config, error) {
	cfg := Config{
		ServiceName: serviceName,
		HTTPAddr:    ":" + getenv("PORT", "8080"), // Cloud Run injects PORT.
		// LISTEN/NOTIFY (the live hub) needs a direct connection, which a
		// transaction-mode pooler cannot give. Hosts that put a pooler in
		// DATABASE_URL (Neon through Vercel) also set DATABASE_URL_UNPOOLED.
		DatabaseURL:  cmp.Or(os.Getenv("DATABASE_URL_UNPOOLED"), os.Getenv("DATABASE_URL")),
		GCPProjectID: getenv("GCP_PROJECT_ID", "shotline-local"),

		LiveTokenSecret: os.Getenv("LIVE_TOKEN_SECRET"),
	}

	var errs []error

	if err := cfg.LogLevel.UnmarshalText([]byte(getenv("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}

	timeout, err := durationEnv("SHUTDOWN_TIMEOUT", 10*time.Second)
	if err != nil {
		errs = append(errs, err)
	}
	cfg.ShutdownTimeout = timeout

	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}

	// errors.Join reports every problem at once instead of one per restart.
	return cfg, errors.Join(errs...)
}

func getenv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func durationEnv(key string, fallback time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}
