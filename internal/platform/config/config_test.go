package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	// Table-driven test: each case is one row; the loop below runs them all.
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string // substring; empty means no error expected
		check   func(t *testing.T, c Config)
	}{
		{
			name: "defaults",
			env:  map[string]string{"DATABASE_URL": "postgres://x"},
			check: func(t *testing.T, c Config) {
				if c.HTTPAddr != ":8080" {
					t.Errorf("HTTPAddr = %q, want :8080", c.HTTPAddr)
				}
				if c.LogLevel != slog.LevelInfo {
					t.Errorf("LogLevel = %v, want info", c.LogLevel)
				}
				if c.ShutdownTimeout != 10*time.Second {
					t.Errorf("ShutdownTimeout = %v, want 10s", c.ShutdownTimeout)
				}
			},
		},
		{
			name: "cloud run port and overrides",
			env: map[string]string{
				"DATABASE_URL": "postgres://x", "PORT": "9000",
				"LOG_LEVEL": "debug", "SHUTDOWN_TIMEOUT": "3s",
			},
			check: func(t *testing.T, c Config) {
				if c.HTTPAddr != ":9000" || c.LogLevel != slog.LevelDebug || c.ShutdownTimeout != 3*time.Second {
					t.Errorf("unexpected config: %+v", c)
				}
			},
		},
		{
			name: "unpooled url wins over the pooled one",
			env:  map[string]string{"DATABASE_URL": "postgres://pooler", "DATABASE_URL_UNPOOLED": "postgres://direct"},
			check: func(t *testing.T, c Config) {
				if c.DatabaseURL != "postgres://direct" {
					t.Errorf("DatabaseURL = %q, want the unpooled one", c.DatabaseURL)
				}
			},
		},
		{
			name:    "missing database url",
			env:     map[string]string{},
			wantErr: "DATABASE_URL is required",
		},
		{
			name:    "reports every error at once",
			env:     map[string]string{"LOG_LEVEL": "loud", "SHUTDOWN_TIMEOUT": "soon"},
			wantErr: "LOG_LEVEL",
			check:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{"DATABASE_URL", "DATABASE_URL_UNPOOLED", "PORT", "LOG_LEVEL", "SHUTDOWN_TIMEOUT"} {
				t.Setenv(k, "") // t.Setenv restores the old value after the test
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			cfg, err := Load("test")

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				if tt.name == "reports every error at once" {
					for _, part := range []string{"SHUTDOWN_TIMEOUT", "DATABASE_URL"} {
						if !strings.Contains(err.Error(), part) {
							t.Errorf("err %q missing %q", err, part)
						}
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			tt.check(t, cfg)
		})
	}
}
