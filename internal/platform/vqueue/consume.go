package vqueue

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/berkegenckaya/shotline/internal/messaging"
)

// tracer is looked up on each use, not kept in a variable, so tests that
// install their own provider see the spans (see the pubsub package).
func tracer() trace.Tracer {
	return otel.Tracer("github.com/berkegenckaya/shotline/internal/platform/vqueue")
}

// Attributes set on a message this package dead-letters.
const (
	AttrSourceConsumer = "shotline_source_consumer"
	AttrDeliveryCount  = "shotline_delivery_count"
)

// ConsumeOptions bound how much work one instance takes on at once.
type ConsumeOptions struct {
	// MaxOutstanding is the backpressure knob: no new messages are leased
	// while this many are being handled.
	MaxOutstanding int
	// Visibility is how long a leased message stays hidden from other
	// consumers. It must cover the slowest handler (a model call).
	Visibility time.Duration
	// IdleWait is the pause after an empty receive, so an idle consumer
	// does not poll in a tight loop.
	IdleWait time.Duration
}

func (o *ConsumeOptions) defaults() {
	if o.MaxOutstanding <= 0 {
		o.MaxOutstanding = 10
	}
	if o.Visibility <= 0 {
		o.Visibility = 2 * time.Minute
	}
	if o.IdleWait <= 0 {
		o.IdleWait = time.Second
	}
}

// Backoff is the delay before delivery number attempt+1: 1s, 2s, 4s ...
// capped at 60s, the same range as the Pub/Sub retry policy.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 7 {
		return time.Minute
	}
	return min(time.Duration(1<<(attempt-1))*time.Second, time.Minute)
}

// Consume polls topic as consumer group until ctx is cancelled, running h
// for each message on its own goroutine. On success the message is acked.
// On failure it is retried with Backoff, unless the error wraps
// ErrPermanent or this was delivery MaxDeliveryAttempts: then it is
// published to the dead-letter topic and acked.
//
// On cancellation Consume stops leasing and waits for the handlers in
// flight; they run on a context that is not cancelled, so a message is not
// abandoned half way through (graceful shutdown).
func Consume(ctx context.Context, c *Client, topic, group string, opts ConsumeOptions, h messaging.Handler, log *slog.Logger) error {
	opts.defaults()
	log.Info("consuming", "broker", "vercel_queues", "topic", topic, "group", group, "max_outstanding", opts.MaxOutstanding)

	// A buffered channel used as a semaphore: sending takes a slot,
	// receiving gives it back, so at most MaxOutstanding handlers run.
	slots := make(chan struct{}, opts.MaxOutstanding)
	var wg sync.WaitGroup
	defer wg.Wait()

	work := context.WithoutCancel(ctx)
	failures := 0
	for {
		// Wait for one free slot before polling, then ask for as many
		// messages as there are free slots (the API caps it at 10).
		select {
		case <-ctx.Done():
			return nil
		case slots <- struct{}{}:
		}
		free := min(opts.MaxOutstanding-len(slots)+1, 10)

		msgs, err := c.Receive(ctx, topic, group, free, opts.Visibility)
		if err != nil {
			<-slots
			if ctx.Err() != nil {
				return nil
			}
			failures++
			log.Warn("receive failed", "topic", topic, "group", group, "err", err)
			if !sleep(ctx, Backoff(failures)) {
				return nil
			}
			continue
		}
		failures = 0
		if len(msgs) == 0 {
			<-slots
			if !sleep(ctx, opts.IdleWait) {
				return nil
			}
			continue
		}

		for i, m := range msgs {
			if i > 0 {
				slots <- struct{}{} // the first message uses the slot taken above
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				handle(work, c, topic, group, m, h, log)
			}()
		}
	}
}

func handle(ctx context.Context, c *Client, topic, group string, m Message, h messaging.Handler, log *slog.Logger) {
	// Continue the trace of the request that wrote the event.
	ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(m.Attributes))
	ctx, span := tracer().Start(ctx, "consume "+group,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("messaging.system", "vercel_queues"),
			attribute.String("messaging.destination.name", topic),
			attribute.String("messaging.consumer.group.name", group),
			attribute.String("messaging.message.id", m.ID),
			attribute.Int("messaging.message.delivery_count", m.DeliveryCount),
		))
	defer span.End()

	err := h(ctx, m.Data)
	if err == nil {
		if err := c.Ack(ctx, topic, group, m.ReceiptHandle); err != nil {
			// The message comes back after the lease; consumers are idempotent.
			log.WarnContext(ctx, "ack failed", "group", group, "message_id", m.ID, "err", err)
		}
		return
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	permanent := errors.Is(err, messaging.ErrPermanent)
	exhausted := m.DeliveryCount >= messaging.MaxDeliveryAttempts
	log.ErrorContext(ctx, "message handling failed",
		"group", group, "message_id", m.ID, "event_id", m.Attributes["event_id"],
		"attempt", m.DeliveryCount, "permanent", permanent, "err", err)

	if permanent || exhausted {
		dlErr := deadLetter(ctx, c, group, m, err)
		if dlErr == nil {
			if err := c.Ack(ctx, topic, group, m.ReceiptHandle); err != nil {
				log.WarnContext(ctx, "ack after dead-lettering failed", "group", group, "message_id", m.ID, "err", err)
			}
			return
		}
		log.ErrorContext(ctx, "dead-lettering failed; leaving the message to retries",
			"group", group, "message_id", m.ID, "err", dlErr)
	}
	if err := c.Retry(ctx, topic, group, m.ReceiptHandle, Backoff(m.DeliveryCount)); err != nil {
		// Without the retry call the lease simply runs out and the
		// message is delivered again then.
		log.WarnContext(ctx, "retry failed", "group", group, "message_id", m.ID, "err", err)
	}
}

// deadLetter publishes m to the dead-letter topic with where it came from
// and why it failed.
func deadLetter(ctx context.Context, c *Client, group string, m Message, cause error) error {
	attrs := make(map[string]string, len(m.Attributes)+3)
	for k, v := range m.Attributes {
		attrs[k] = v
	}
	attrs[AttrSourceConsumer] = group
	attrs[AttrDeliveryCount] = strconv.Itoa(max(m.DeliveryCount, 1))
	msg := cause.Error()
	if len(msg) > 1024 {
		msg = msg[:1024]
	}
	attrs[messaging.AttrError] = msg
	// Publish would use event_id as the idempotency key; give the
	// dead-letter copy a key of its own so it is never mistaken for one.
	return c.publish(ctx, messaging.DeadLetterTopic, m.Data, attrs, "dlq:"+group+":"+m.ID)
}

// sleep waits for d or until ctx is cancelled; it reports whether to go on.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
