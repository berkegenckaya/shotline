// Command shotctl is the operator CLI: migrations and device provisioning.
//
//	shotctl migrate
//	shotctl create-device -athlete "Ada Lovelace" -device "Bay 3"
//	shotctl replay-dlq [-dry-run] [-idle 5s]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	gpubsub "cloud.google.com/go/pubsub/v2"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/platform/postgres"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/pubsub"
)

const usage = `usage: shotctl <command> [flags]

commands:
  migrate         apply database migrations
  create-device   create an athlete and a device, print its API key
  replay-dlq      republish dead-lettered messages to their original topics`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "shotctl:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if args[0] == "replay-dlq" {
		return replayDLQ(ctx, args[1:])
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return errors.New("DATABASE_URL is required")
	}

	switch args[0] {
	case "migrate":
		if err := postgres.Migrate(ctx, dbURL); err != nil {
			return err
		}
		fmt.Println("migrations applied")
		return nil
	case "create-device":
		return createDevice(ctx, dbURL, args[1:])
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

func createDevice(ctx context.Context, dbURL string, args []string) error {
	fs := flag.NewFlagSet("create-device", flag.ContinueOnError)
	athlete := fs.String("athlete", "", "athlete name (required)")
	device := fs.String("device", "launch monitor", "device name")
	hand := fs.String("hand", "right", "athlete handedness: right or left")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *athlete == "" {
		return errors.New("-athlete is required")
	}

	pool, err := postgres.Connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)

	a, err := q.CreateAthlete(ctx, db.CreateAthleteParams{Name: *athlete, Handedness: *hand})
	if err != nil {
		return fmt.Errorf("create athlete: %w", err)
	}
	key, hash, err := auth.NewAPIKey()
	if err != nil {
		return err
	}
	d, err := q.CreateDevice(ctx, db.CreateDeviceParams{AthleteID: a.ID, Name: *device, ApiKeyHash: hash})
	if err != nil {
		return fmt.Errorf("create device: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	fmt.Printf("athlete_id: %s\ndevice_id:  %s\napi_key:    %s\n\nThe API key is shown only once; only its hash is stored.\n",
		a.ID, d.ID, key)
	return nil
}

func replayDLQ(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("replay-dlq", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "print dead-lettered messages without replaying them")
	idle := fs.Duration("idle", 5*time.Second, "stop after this long without a message")
	if err := fs.Parse(args); err != nil {
		return err
	}
	project := os.Getenv("GCP_PROJECT_ID")
	if project == "" {
		return errors.New("GCP_PROJECT_ID is required")
	}

	client, err := gpubsub.NewClient(ctx, project)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	pub := pubsub.NewPublisher(client)
	defer pub.Stop()

	n, err := pubsub.ReplayDeadLetters(ctx, client, pub, pubsub.ReplayOptions{Idle: *idle, DryRun: *dryRun}, os.Stdout)
	fmt.Printf("replayed %d message(s)\n", n)
	return err
}
