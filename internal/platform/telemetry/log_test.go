package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestLoggerAddsTrace(t *testing.T) {
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{0x4b, 0xf9, 0x2f, 0x35, 0x77, 0xb3, 0x4d, 0xa6, 0xa3, 0xce, 0x92, 0x9d, 0x0e, 0x0e, 0x47, 0x36},
		SpanID:     trace.SpanID{0x00, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7},
		TraceFlags: trace.FlagsSampled,
	})
	withSpan := trace.ContextWithSpanContext(context.Background(), sc)

	tests := []struct {
		name      string
		log       func(*slog.Logger)
		wantTrace string
	}{
		{"context with a span", func(l *slog.Logger) { l.InfoContext(withSpan, "hi") },
			"projects/p1/traces/4bf92f3577b34da6a3ce929d0e0e4736"},
		// With returns a new handler; the trace fields must survive it.
		{"after With", func(l *slog.Logger) { l.With("k", "v").InfoContext(withSpan, "hi") },
			"projects/p1/traces/4bf92f3577b34da6a3ce929d0e0e4736"},
		{"context without a span", func(l *slog.Logger) { l.InfoContext(context.Background(), "hi") }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			tt.log(NewLogger(&buf, "svc", "p1", slog.LevelInfo))

			var entry map[string]any
			if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			got, _ := entry["logging.googleapis.com/trace"].(string)
			if got != tt.wantTrace {
				t.Errorf("trace = %q, want %q", got, tt.wantTrace)
			}
			if tt.wantTrace != "" && entry["logging.googleapis.com/spanId"] != "00f067aa0ba902b7" {
				t.Errorf("spanId = %v", entry["logging.googleapis.com/spanId"])
			}
		})
	}
}
