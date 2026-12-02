package pubsub

import (
	"context"
	"errors"
	"log/slog"
	"strconv"

	"cloud.google.com/go/pubsub/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// tracer is looked up on each use rather than kept in a variable: a
// tracer taken from the global provider stays tied to the first provider
// ever installed, so tests that install their own would miss spans.
func tracer() trace.Tracer {
	return otel.Tracer("github.com/berkegenckaya/shotline/internal/platform/pubsub")
}

// Handler processes one message payload. Returning nil acks the message;
// returning an error nacks it so Pub/Sub redelivers it with backoff, and
// after MaxDeliveryAttempts moves it to the dead-letter topic. An error
// wrapping ErrPermanent skips the retries (see ConsumeOptions.DeadLetter).
type Handler func(ctx context.Context, data []byte) error

// ErrPermanent marks a failure no retry can fix: a payload that does not
// decode, input the domain rejects, a model that refuses. Retrying such a
// message only delays it and spends money on the way to the same result.
var ErrPermanent = errors.New("permanent failure")

// Attributes set on a message this package dead-letters itself. They are
// the names Pub/Sub uses when it dead-letters a message, so replay and
// inspection treat both the same.
const (
	attrSourceSubscription = "CloudPubSubDeadLetterSourceSubscription"
	attrDeliveryCount      = "CloudPubSubDeadLetterSourceDeliveryCount"
	// AttrError holds why a message was dead-lettered early.
	AttrError = "shotline_error"
)

// ConsumeOptions bound how much work one instance takes on at once.
type ConsumeOptions struct {
	// MaxOutstanding is the backpressure knob: the client stops pulling
	// once this many messages are in flight, instead of buffering without limit.
	MaxOutstanding int
	// DeadLetter, when set, receives a message as soon as its handler
	// fails with ErrPermanent; the message is then acked. If that publish
	// fails, the message is nacked and takes the usual retry path.
	DeadLetter *Publisher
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
		// Continue the trace of the request that wrote the event (its
		// traceparent rode in the attributes); a message without one starts
		// a new trace.
		ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(m.Attributes))
		ctx, span := tracer().Start(ctx, "consume "+subscriptionID,
			trace.WithSpanKind(trace.SpanKindConsumer),
			trace.WithAttributes(
				attribute.String("messaging.system", "gcp_pubsub"),
				attribute.String("messaging.destination.subscription.name", subscriptionID),
				attribute.String("messaging.message.id", m.ID),
				attribute.Int("messaging.gcp_pubsub.message.delivery_attempt", attempt),
			))
		defer span.End()

		if err := h(ctx, m.Data); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			permanent := errors.Is(err, ErrPermanent)
			log.ErrorContext(ctx, "message handling failed",
				"subscription", subscriptionID, "message_id", m.ID,
				"event_id", m.Attributes["event_id"], "attempt", attempt, "permanent", permanent, "err", err)
			if permanent && opts.DeadLetter != nil {
				dlErr := deadLetter(ctx, opts.DeadLetter, subscriptionID, m, attempt, err)
				if dlErr == nil {
					m.Ack()
					return
				}
				log.ErrorContext(ctx, "dead-lettering failed; leaving the message to retries",
					"subscription", subscriptionID, "message_id", m.ID, "err", dlErr)
			}
			m.Nack()
			return
		}
		m.Ack()
	})
}

// deadLetter publishes m to DeadLetterTopic with its attributes, where it
// came from and why it failed.
func deadLetter(ctx context.Context, pub *Publisher, subscriptionID string, m *pubsub.Message, attempt int, cause error) error {
	attrs := make(map[string]string, len(m.Attributes)+3)
	for k, v := range m.Attributes {
		attrs[k] = v
	}
	attrs[attrSourceSubscription] = subscriptionID
	attrs[attrDeliveryCount] = strconv.Itoa(max(attempt, 1))
	msg := cause.Error()
	if len(msg) > 1024 {
		msg = msg[:1024]
	}
	attrs[AttrError] = msg
	// Keep the ordering key, as Pub/Sub does when it dead-letters: replay
	// republishes with it, so the message rejoins its session's order.
	return pub.Publish(ctx, DeadLetterTopic, m.OrderingKey, m.Data, attrs)
}
