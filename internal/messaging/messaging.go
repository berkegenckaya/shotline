// Package messaging holds what every message broker adapter shares: the
// handler contract, the permanent-failure marker and the dead-letter rules.
// The Pub/Sub and Vercel Queues adapters both implement these, so the
// consumers in internal/processor do not know which broker delivers to them.
package messaging

import (
	"context"
	"errors"
)

// Handler processes one message payload. Returning nil acks the message;
// returning an error leaves it to the broker's retries, and after
// MaxDeliveryAttempts it moves to DeadLetterTopic. An error wrapping
// ErrPermanent skips the retries and goes to the dead-letter topic at once.
type Handler func(ctx context.Context, data []byte) error

// ErrPermanent marks a failure no retry can fix: a payload that does not
// decode, input the domain rejects, a model that refuses. Retrying such a
// message only delays it and spends money on the way to the same result.
var ErrPermanent = errors.New("permanent failure")

// DeadLetterTopic receives messages that failed MaxDeliveryAttempts times
// or failed with ErrPermanent.
const DeadLetterTopic = "shotline.dead-letter"

// MaxDeliveryAttempts before a message is dead-lettered.
const MaxDeliveryAttempts = 5

// AttrError holds why a message was dead-lettered early.
const AttrError = "shotline_error"
