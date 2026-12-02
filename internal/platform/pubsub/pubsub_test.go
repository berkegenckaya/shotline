package pubsub_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gpubsub "cloud.google.com/go/pubsub/v2"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/berkegenckaya/shotline/internal/platform/pubsub"
)

// startEmulator runs the official Pub/Sub emulator and points the client
// library at it through PUBSUB_EMULATOR_HOST, exactly as local dev does.
func startEmulator(t *testing.T) *gpubsub.Client {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: needs Docker")
	}
	ctx := context.Background()
	ctr, err := testcontainers.Run(ctx, "gcr.io/google.com/cloudsdktool/google-cloud-cli:emulators",
		testcontainers.WithCmd("gcloud", "beta", "emulators", "pubsub", "start",
			"--host-port=0.0.0.0:8085", "--project=test"),
		testcontainers.WithExposedPorts("8085/tcp"),
		testcontainers.WithWaitStrategy(wait.ForLog("Server started").WithStartupTimeout(90*time.Second)),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start emulator: %v", err)
	}
	endpoint, err := ctr.PortEndpoint(ctx, "8085/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PUBSUB_EMULATOR_HOST", endpoint)

	c, err := gpubsub.NewClient(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestPoisonMessageIsDeadLetteredAndReplayed(t *testing.T) {
	c := startEmulator(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := pubsub.EnsureTopology(ctx, c, []string{"shots"},
		[]pubsub.Subscription{{ID: "shots.sub", Topic: "shots"}}); err != nil {
		t.Fatal(err)
	}
	pub := pubsub.NewPublisher(c)
	defer pub.Stop()

	// The handler is "broken" until we deploy a fix halfway through the test.
	var broken atomic.Bool
	broken.Store(true)
	var attempts, successes atomic.Int32
	handler := func(_ context.Context, data []byte) error {
		if broken.Load() {
			attempts.Add(1)
			return errors.New("bug in handler")
		}
		if string(data) == "shot-1" {
			successes.Add(1)
		}
		return nil
	}

	consumeCtx, stopConsume := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- pubsub.Consume(consumeCtx, c, "shots.sub", pubsub.ConsumeOptions{MaxOutstanding: 10},
			handler, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	if err := pub.Publish(ctx, "shots", "session-1", []byte("shot-1"), map[string]string{"topic": "shots"}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, ctx, "message dead-lettered after max attempts", func() bool {
		return attempts.Load() >= pubsub.MaxDeliveryAttempts
	})
	time.Sleep(time.Second) // let the emulator move it to the dead-letter topic

	broken.Store(false) // "deploy the fix"
	n, err := pubsub.ReplayDeadLetters(ctx, c, pub, pubsub.ReplayOptions{Idle: 3 * time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("replayed %d messages, want 1", n)
	}

	waitFor(t, ctx, "replayed message processed", func() bool { return successes.Load() == 1 })

	stopConsume()
	if err := <-done; err != nil {
		t.Fatalf("consume returned %v", err)
	}
}

func TestPermanentFailureIsDeadLetteredAtOnce(t *testing.T) {
	c := startEmulator(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := pubsub.EnsureTopology(ctx, c, []string{"sessions"},
		[]pubsub.Subscription{{ID: "sessions.sub", Topic: "sessions"}}); err != nil {
		t.Fatal(err)
	}
	pub := pubsub.NewPublisher(c)
	defer pub.Stop()

	var broken atomic.Bool
	broken.Store(true)
	var attempts, successes atomic.Int32
	handler := func(_ context.Context, data []byte) error {
		if broken.Load() {
			attempts.Add(1)
			return fmt.Errorf("%w: model refused", pubsub.ErrPermanent)
		}
		if string(data) == "session-closed" {
			successes.Add(1)
		}
		return nil
	}

	consumeCtx, stopConsume := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- pubsub.Consume(consumeCtx, c, "sessions.sub",
			pubsub.ConsumeOptions{MaxOutstanding: 10, DeadLetter: pub},
			handler, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	if err := pub.Publish(ctx, "sessions", "session-1", []byte("session-closed"), map[string]string{"topic": "sessions"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, "first attempt", func() bool { return attempts.Load() == 1 })
	// With retries the second delivery would come after the 1s minimum
	// backoff; give it well over that to show it never comes.
	time.Sleep(3 * time.Second)
	if n := attempts.Load(); n != 1 {
		t.Fatalf("handler ran %d times, want 1: a permanent failure must not be retried", n)
	}

	broken.Store(false) // "deploy the fix"
	var out strings.Builder
	n, err := pubsub.ReplayDeadLetters(ctx, c, pub, pubsub.ReplayOptions{Idle: 3 * time.Second}, &out)
	if err != nil {
		t.Fatal(err)
	}
	// The replay log shows where it came from, as for Pub/Sub's own dead letters.
	if n != 1 || !strings.Contains(out.String(), "sessions.sub") || !strings.Contains(out.String(), "1 deliveries") {
		t.Fatalf("replayed %d messages; log:\n%s", n, out.String())
	}
	waitFor(t, ctx, "replayed message processed", func() bool { return successes.Load() == 1 })

	stopConsume()
	if err := <-done; err != nil {
		t.Fatalf("consume returned %v", err)
	}
}

func TestConsumeContinuesTheTraceInTheAttributes(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})

	c := startEmulator(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := pubsub.EnsureTopology(ctx, c, []string{"shots"},
		[]pubsub.Subscription{{ID: "shots.sub", Topic: "shots"}}); err != nil {
		t.Fatal(err)
	}
	pub := pubsub.NewPublisher(c)
	defer pub.Stop()

	// What the relay publishes: the attributes of an outbox row written
	// inside trace 4bf9…4736 by span 00f0…02b7.
	const traceID, parentID = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	attrs := map[string]string{"event_id": "e1", "traceparent": "00-" + traceID + "-" + parentID + "-01"}

	seen := make(chan trace.SpanContext, 1)
	consumeCtx, stopConsume := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- pubsub.Consume(consumeCtx, c, "shots.sub", pubsub.ConsumeOptions{MaxOutstanding: 1},
			func(ctx context.Context, _ []byte) error {
				seen <- trace.SpanContextFromContext(ctx)
				return nil
			}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	if err := pub.Publish(ctx, "shots", "session-1", []byte("shot"), attrs); err != nil {
		t.Fatal(err)
	}

	var got trace.SpanContext
	select {
	case got = <-seen:
	case <-ctx.Done():
		t.Fatal("message never handled")
	}
	stopConsume()
	if err := <-done; err != nil {
		t.Fatalf("consume returned %v", err)
	}

	// The handler runs in the request's trace, inside a span of its own
	// whose parent is the span that wrote the event.
	if got.TraceID().String() != traceID {
		t.Fatalf("handler trace = %s, want %s", got.TraceID(), traceID)
	}
	var consumer sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if s.SpanContext().SpanID() == got.SpanID() {
			consumer = s
		}
	}
	if consumer == nil {
		t.Fatal("the handler's span was not recorded")
	}
	if consumer.Name() != "consume shots.sub" || consumer.Parent().SpanID().String() != parentID {
		t.Errorf("span %q with parent %s; want %q under %s",
			consumer.Name(), consumer.Parent().SpanID(), "consume shots.sub", parentID)
	}
}

func waitFor(t *testing.T, ctx context.Context, what string, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for: %s", what)
		case <-tick.C:
		}
	}
}
