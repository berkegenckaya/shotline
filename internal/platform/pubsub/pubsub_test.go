package pubsub_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	gpubsub "cloud.google.com/go/pubsub/v2"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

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
