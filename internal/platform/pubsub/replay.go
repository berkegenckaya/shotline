package pubsub

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/pubsub/v2"
)

// ReplayOptions control a dead-letter replay.
type ReplayOptions struct {
	// Idle stops the replay once no message has arrived for this long.
	Idle time.Duration
	// DryRun prints messages and leaves them in the dead-letter queue.
	DryRun bool
}

// ReplayDeadLetters moves messages from the dead-letter queue back to the
// topic they were originally published to (the "topic" attribute every
// shotline event carries). Run it after the bug that poisoned them is fixed.
// Consumers are idempotent, so replaying a message twice is harmless.
func ReplayDeadLetters(ctx context.Context, c *pubsub.Client, pub *Publisher, opts ReplayOptions, out io.Writer) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu       sync.Mutex
		replayed int
		firstErr error
		lastSeen = time.Now()
	)

	// Stop after a quiet period: there is no "queue is empty" signal in Pub/Sub.
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				mu.Lock()
				idle := time.Since(lastSeen) > opts.Idle
				mu.Unlock()
				if idle {
					cancel()
					return
				}
			}
		}
	}()

	sub := c.Subscriber(DeadLetterTopic + ".inspect")
	sub.ReceiveSettings.MaxOutstandingMessages = 1 // one at a time keeps output readable

	err := sub.Receive(ctx, func(ctx context.Context, m *pubsub.Message) {
		mu.Lock()
		lastSeen = time.Now()
		mu.Unlock()

		topic := m.Attributes["topic"]
		_, _ = fmt.Fprintf(out, "message %s from %s (topic %q, %s deliveries): %.120s\n",
			m.ID, m.Attributes["CloudPubSubDeadLetterSourceSubscription"], topic,
			m.Attributes["CloudPubSubDeadLetterSourceDeliveryCount"], m.Data)

		if opts.DryRun {
			m.Nack()
			return
		}
		if topic == "" {
			_, _ = fmt.Fprintln(out, "  skipped: no topic attribute")
			m.Nack()
			return
		}

		attrs := map[string]string{}
		for k, v := range m.Attributes {
			// Drop what dead-lettering added, by Pub/Sub or by Consume.
			if !strings.HasPrefix(k, "CloudPubSubDeadLetter") && k != AttrError {
				attrs[k] = v
			}
		}
		if err := pub.Publish(ctx, topic, m.OrderingKey, m.Data, attrs); err != nil {
			mu.Lock()
			if firstErr == nil {
				firstErr = fmt.Errorf("republish %s: %w", m.ID, err)
			}
			mu.Unlock()
			m.Nack()
			return
		}
		m.Ack()
		mu.Lock()
		replayed++
		mu.Unlock()
	})

	mu.Lock()
	defer mu.Unlock()
	if firstErr != nil {
		return replayed, firstErr
	}
	return replayed, err
}
