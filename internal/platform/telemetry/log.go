// Package telemetry sets up logging (and later tracing and metrics).
package telemetry

import (
	"io"
	"log/slog"
)

// NewLogger returns a JSON logger whose field names match what Google Cloud
// Logging expects, so Cloud Run logs get proper severity levels and messages
// without any extra agent or parsing config.
func NewLogger(w io.Writer, service string, level slog.Leveler) *slog.Logger {
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		AddSource:   true,
		ReplaceAttr: gcpAttrs,
	})
	return slog.New(h).With("service", service)
}

func gcpAttrs(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.MessageKey:
		a.Key = "message"
	case slog.LevelKey:
		a.Key = "severity"
		if lvl, ok := a.Value.Any().(slog.Level); ok && lvl == slog.LevelWarn {
			a.Value = slog.StringValue("WARNING") // Cloud Logging spelling.
		}
	case slog.SourceKey:
		a.Key = "logging.googleapis.com/sourceLocation"
	}
	return a
}
