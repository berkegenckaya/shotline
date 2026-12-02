package pubsub

import (
	"context"
	"log/slog"

	"cloud.google.com/go/pubsub/v2"
)

// Handler processes one message payload. Returning nil acks the message;
// returning an error nacks it so Pub/Sub redelivers it with backoff, and
// after MaxDeliveryAttempts moves it to the dead-letter topic.
type Handler func(ctx context.Context, data []byte) error

// ConsumeOptions bound how much work one instance takes on at once.
type ConsumeOptions struct {
	// MaxOutstanding is the backpressure knob: the client stops pulling
	// once this many messages are in flight, instead of buffering without limit.
	MaxOutstanding int
}

// Consume receives from subscriptionID until ctx is cancelled. Receive runs
// handlers concurrently on its own goroutines; on cancellation it waits for
// in-flight handlers to return before Consume does (graceful shutdown).
func Consume(ctx context.Context, c *pubsub.Client, subscriptionID string, opts ConsumeOptions, h Handler, log *slog.Logger) error {
	sub := c.Subscriber(subscriptionID)
	sub.ReceiveSettings.MaxOutstandingMessages = opts.MaxOutstanding

	log.Info("consuming", "subscription", subscriptionID, "max_outstanding", opts.MaxOutstanding)
	return sub.Receive(ctx, func(ctx context.Context, m *pubsub.Message) {
		attempt := 0
		if m.DeliveryAttempt != nil {
			attempt = *m.DeliveryAttempt
		}
		if err := h(ctx, m.Data); err != nil {
			log.Error("message handling failed",
				"subscription", subscriptionID, "message_id", m.ID,
				"event_id", m.Attributes["event_id"], "attempt", attempt, "err", err)
			m.Nack()
			return
		}
		m.Ack()
	})
}
